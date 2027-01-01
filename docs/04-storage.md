# 4. Storage and recovery

Memory is lost when the process stops, so every change is first appended to a log file. Replaying the log rebuilds the data.

## Durability settings

Writing a file has two stages: `write()` hands the data to the operating system, and `fsync()` forces it onto the disk. DuraKV calls `write()` before replying to every change. The setting controls `fsync()`.

| `--fsync` | DuraKV crashes or is killed | OS crash or power loss | Speed |
|---|---|---|---|
| `always` | No confirmed write lost | No confirmed write lost* | Slowest |
| `everysec` (default) | No confirmed write lost | About the last second may be lost | Fast |
| `no` | No confirmed write lost | More may be lost; the OS decides | Fastest |

\* Assuming the disk honours flush requests.

When the log is first created, DuraKV writes the header, flushes the file, and then flushes its folder before accepting clients. Without the folder flush, a power loss could remove the new file entirely, even in `always` mode.

`kill -9` ends the process but not the operating system, which still holds the written data. That is why the crash demo loses nothing even with `everysec`. It does not prove safety against power loss.

## File format

The log is `durakv.aof` in the `--dir` folder. Next to it, `durakv.lock` stops a second DuraKV process from using the same folder, which would corrupt the log. The operating system releases the lock when the process ends, even after `kill -9`.

The file starts with a 7-byte header: `DURAKV` and a version byte. Records follow (integers are little-endian):

| Field | Size | Meaning |
|---|---|---|
| checksum | 4 bytes | CRC32C of everything after this field |
| payload length | 4 bytes | Size of the fields below |
| operation | 1 byte | 1 = `SET`, 2 = `DEL`, 3 = `EXPIRE` |
| expiry | 8 bytes | Unix time in ms; 0 means none |
| key length | 4 bytes | |
| key | variable | |
| value | variable | Rest of the payload; empty unless `SET` |

Records are checked against the same rules before writing and after reading, so DuraKV never writes a record that it would refuse at the next start.

### The log stores results, not commands

| Command | What is logged |
|---|---|
| `SET otp 1234 EX 5` | `SET` with the exact expiry time |
| `INCR views` | `SET views 42` with its current expiry |
| `PERSIST key` | `EXPIRE` with expiry 0 |
| Eviction | `DEL` |
| Natural expiry | Nothing; the expiry time is already logged |

Storing "5 seconds" would restart the countdown at every recovery. Storing the exact time avoids that.

## Recovery

1. Delete any leftover temporary compaction file.
2. Read the header, then each record, checking length and checksum.
3. Apply records in order, **ignoring expiry during replay**.
4. After the last record, remove expired keys.
5. If the data is over the memory limit, evict keys and log each one as `DEL`, so they don't return on the next restart.
6. `fsync` the log, because after a crash it may hold records that never reached the disk.
7. Start accepting clients.

Step 3 matters. Suppose a key is set with an expiry, then made permanent with `PERSIST`. If replay happens after the original expiry time and drops the key early, `PERSIST` finds nothing and permanent data is lost.

### Damaged logs

| Situation | Likely cause | Action |
|---|---|---|
| The file is shorter than the header, but matches the start of a valid one (including an empty file) | Crash while creating the log | Treat it as an empty log and write the header again |
| The header is wrong | Not a DuraKV log, or an unsupported version | Refuse to start, even with `--repair` |
| The last record is incomplete or fails its checksum | Crash during a write | Save the damaged tail to a side file, cut it off, warn, and start |
| A record with an impossible length, or with a correct checksum but invalid contents | Disk corruption, or a file from another version | Refuse to start and report the position, even if it is the last record |
| A bad record with more data after it | Disk corruption, or power loss with several unflushed writes | Refuse to start and report the position |

With `--repair`, the last two cases are also cut at the first bad record, after saving the rest. It is a manual choice because valid records may follow.

Anything removed is first saved and flushed to `durakv.aof.damaged-<number>` in the same folder. If that copy can't be made, the log is left alone and DuraKV doesn't start. These copies are never deleted automatically.

`--repair` is meant for one start, not for permanent use. It never touches a file with a wrong header.

**Known ambiguity:** a corrupted length field can make a middle record look like an incomplete last one. Lengths above the limit are treated as corruption, and the side file preserves whatever was cut.

## Write failures

- **`write()` fails**, for example because the disk is full: cut the file back to the last good record and return an error. The change was not made, and later writes work again once the problem is gone. If cutting back also fails, refuse all writes until restart.
- **`fsync()` fails:** refuse all writes until restart. Retrying is unsafe, because the OS may already have dropped the unsaved data.

Reads continue to work in both cases.

**An error means "not confirmed", not "not saved".** If `fsync()` fails in `always` mode, the map is not changed, but the record is already in the file and may be applied after a restart.

## Compaction

A counter increased a million times has a million log records but only one useful value. Compaction writes a new log containing only current data.

1. Take the lock, copy the key, value and expiry of every entry, and note the current end of the log. Release the lock.
2. Write the entries to a temporary file, `durakv.aof.compact`. Clients continue, and their changes still go to the old log.
3. Copy the changes made since step 1 from the old log to the temporary file, and `fsync` it. Repeat until little is left.
4. Take the lock, copy the last changes, and `fsync` the temporary file.
5. Rename the temporary file over the old log, `fsync` the folder, switch to the new file, and release the lock.

Step 1 copies the fields, not pointers to live entries, because `INCR` or `EXPIRE` could change an entry while it is being written. Values are shared, not copied, because the engine never modifies one in place. Entries are written least recently used first, so the order of use also survives a restart.

The rename is atomic, so a crash leaves either the complete old log or the complete new one. Flushing the folder makes the rename itself durable before new writes are accepted. If that flush fails, writes are refused until restart, because a power loss could bring back the old log without them.

If any earlier step fails, for example because the disk is full, the old log stays in use.

Compaction starts when the log is over 64 MiB **and** more than twice the size that the current data needs, or when a client sends `BGREWRITEAOF`. This is checked every second, and a minute after a failure. Only one compaction runs at a time.

Costs: extra memory for the entry list, extra disk space for the second file, and two short pauses. In one test with 100,000 keys and about 148,000 writes per second, the pause at the end took 5 to 12 ms, and no request of a test client waited longer than 23 ms.

## Known limitations

- Expiry depends on the system clock. Moving the clock changes when keys expire.
- LRU order is not saved, so after a restart it follows log order.
- Recovery time grows with log size.
- With `everysec`, a disk that takes longer than a second to flush makes the possible loss longer too. Writes are not paused to wait for it.
- The folder lock uses `flock`, so DuraKV runs on Linux and macOS but not on Windows.
