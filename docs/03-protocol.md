# 3. Protocol and commands

DuraKV uses a subset of **RESP2**, the Redis protocol, so existing Redis clients can talk to it.

## Wire format

A command is an array of length-prefixed strings. `GET name` is sent as:

```
*2\r\n$3\r\nGET\r\n$4\r\nname\r\n
```

| Reply | Example | Used for |
|---|---|---|
| Simple string | `+OK\r\n` | Success |
| Error | `-ERR unknown command\r\n` | Failure |
| Integer | `:1\r\n` | Counts |
| Bulk string | `$5\r\nHarsh\r\n` | Values |
| Null | `$-1\r\n` | Missing key |
| Array | `*0\r\n` | Lists |

Because lengths come first, keys and values can hold any bytes, including newlines. TCP is a stream, so the parser must handle a command split across several reads, and several commands arriving in one read (pipelining).

## Commands

| Command | Reply |
|---|---|
| `PING [message]` | `PONG`, or the message |
| `ECHO message` | The message |
| `SET key value [EX seconds \| PX ms] [NX \| XX]` | `OK`, or null if the `NX`/`XX` condition failed |
| `GET key` | The value, or null |
| `DEL key [key ...]` | Number of keys removed |
| `EXISTS key [key ...]` | Number found |
| `INCR key` | The new value |
| `EXPIRE key seconds` | 1 if set, 0 if the key is missing |
| `TTL key` | Seconds left, -1 if no expiry, -2 if missing |
| `PERSIST key` | 1 if an expiry was removed, otherwise 0 |
| `DBSIZE` | Number of keys; may briefly include expired keys that are not removed yet |
| `INFO [section]` | Server statistics as text; see [statistics](#statistics) |
| `BGREWRITEAOF` | Starts log compaction |
| `COMMAND` | An empty array; `redis-cli` asks for this when it connects |

Details to preserve:

- A plain `SET` on an existing key removes its expiry.
- `INCR` treats a missing key as 0, keeps an existing expiry, and returns an error for non-integers or overflow. As in Redis, only the plain form counts as an integer: `+5`, `007` and `-0` are errors.
- A key repeated in one command is counted once by `DEL` and every time by `EXISTS`.
- `NX` sets only if the key is missing; `XX` sets only if it exists.
- `EXPIRE` with zero or a negative time deletes the key. `SET` with such a time is an error.
- `TTL` is rounded to the nearest second, so a key with less than half a second left returns 0.

## Statistics

`INFO` uses the format of Redis, and its names where the meaning is the same, so `redis-cli --stat` works. Counts start at zero when the server starts.

| Name | Meaning |
|---|---|
| `process_id` | ID of the server process; the web demo uses it to check who answers |
| `connected_clients`, `rejected_connections` | Clients now, and refused because of `--maxclients` |
| `used_memory` | Estimated memory for the data; this is what `--maxmemory` limits |
| `process_memory` | Memory that Go holds for the whole program |
| `aof_current_size`, `aof_rewrites` | Size of the log in bytes, and finished compactions |
| `aof_last_write_status` | `err` while changes can't be saved, otherwise `ok`. **Worth an alert.** |
| `instantaneous_ops_per_sec` | Commands in the last full second |
| `keyspace_hits`, `keyspace_misses` | `GET`s that found a value or didn't. Redis counts other reads too. |
| `expired_keys`, `evicted_keys` | Keys removed because of their expiry or the memory limit |

## Limits

| Limit | Value |
|---|---|
| Key size | 64 KiB |
| Value size | 1 MiB |
| Arguments per command | 1,024 |
| All arguments of one command together | 2 MiB |
| Time for one complete command to arrive, including idle time | 5 minutes |
| Time for a client to accept waiting replies | 30 seconds |

Lengths are checked **before** memory is allocated, so a client can't claim a huge value and exhaust the server. Memory for a large argument is then allocated as its bytes arrive. The total limit exists because 1,024 arguments of 1 MiB each would otherwise allow a 1 GiB command.

## Errors

A wrong command or argument returns an error and keeps the connection open. Malformed RESP returns an error and closes it, because the server can no longer tell where the next command starts. Going over a limit on value size, argument count or total size also closes it, since the rest of the command is never read. A key that is too long is an ordinary error.

## Differences from Redis

- **Inline commands** (plain text such as `PING` typed into `telnet`) are not supported. Every command must be an array.
- The two bytes after each argument must be `\r\n`. Redis skips them without checking.

Like Redis, empty arrays are ignored, and lengths such as `+1` or `01` are errors.
