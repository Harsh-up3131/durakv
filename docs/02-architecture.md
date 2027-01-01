# 2. Architecture

## Components

```
                 public                         private
┌─────────┐  HTTPS  ┌───────┐  HTTP  ┌─────────┐  RESP/TCP  ┌──────────────────┐
│ browser │ ──────► │ proxy │ ─────► │ gateway │ ─────────► │ DuraKV server    │
└─────────┘         └───────┘        └─────────┘            │  connections     │
                                                            │  parser          │
                     redis-cli (local use) ───────────────► │  engine ──► log  │
                                                            └──────────────────┘
```

| Component | Responsibility | Must not do |
|---|---|---|
| **Server** | Accept connections, one goroutine each | Know how data is stored |
| **Parser** (`resp`) | Turn bytes into commands and replies into bytes | Know what commands mean |
| **Engine** | Apply commands: map, expiry, LRU, ordering | Know about sockets |
| **Log** (`aof`) | Append, flush, replay and compact records | Know about commands |
| **Gateway** | Web page, limits, demo sessions, crash button | Touch the engine's files |

The engine and parser can each be tested without a network. The gateway is a normal client, so the database works fully without it.

## Life of a write: `SET name Harsh`

1. The connection's goroutine reads bytes, and the parser returns `["SET", "name", "Harsh"]`.
2. The server checks the arguments and calls the engine.
3. The command joins a queue. If a log write is running, it waits. When that ends, the first command in the queue takes the engine's lock and handles all of them as one batch:
4. For each command, it evicts the least recently used keys if memory is short, and updates the map and the LRU list.
5. It appends all changes of the batch to the log in one write. In `always` mode it also waits for the disk.
6. It releases the lock. Until then no other client could see the changes.
7. Each client receives its reply, here `+OK`.

If step 5 fails, all changes of the batch are undone. Each command is then tried again alone, and gets its own result or error. A write that gets an error is unconfirmed, and may still appear after a restart; see [write failures](04-storage.md#write-failures).

## Life of a read: `GET name`

The engine takes the lock, checks whether the key has expired, moves it to the front of the LRU list, and returns the value. The disk is not touched.

## Concurrency

One mutex protects the map, the LRU list and the order of log appends. This guarantees that **the log order is the order in which changes were applied**, so replay gives the same result.

A read-write lock would not help much: `GET` also updates the LRU list, so it is a write internally. See [D4](decisions.md#d4-one-mutex-around-the-engine).

The cost is that a slow disk makes every client wait, including readers. Saving many waiting commands in one write keeps this small; see [D13](decisions.md#d13-save-waiting-commands-in-one-write) and the [results](05-testing.md#results).

## Data structures

| Structure | Used for | Cost |
|---|---|---|
| Hash map: key → entry | Lookup | O(1) average |
| Doubly linked list of entries | LRU order | O(1) move and remove |
| Expiry time on each entry | TTL | O(1) check |

An entry holds its key, value, expiry time and list links. Memory use is an estimate: key length + value length + 128 bytes per key, and 48 more if it has an expiry. A test keeps this within 20% of real use.

## Memory limit

When a change would take the estimate over `--maxmemory`, the least recently used keys are evicted first. The key being changed is never evicted. A key and value that could not fit even in an empty store are refused with an error.

- `GET`, `SET`, `INCR`, `EXPIRE` and `PERSIST` count as using a key. `EXISTS` and `TTL` don't, as in Redis.
- **The limit covers the data, not the whole process.** Go lets garbage build up before it cleans, so plan for two to three times the limit. In one test, a 64 MiB limit gave a process of 146 MB.
- While the log is replayed at startup, memory can go over the limit, because expired keys are kept until the end.

## Expiry

- **On access:** an expired key is removed when someone asks for it.
- **In the background:** a periodic task samples keys that have an expiry and removes expired ones, so forgotten keys don't hold memory forever. Every 100 ms it checks about 20 of them, and repeats at once while more than a quarter had expired. Other commands can run between samples.

## Planned layout

```
cmd/durakv/            server entry point, and the crash test
cmd/durakv-gateway/    web demo entry point
internal/resp/         protocol parser and writer
internal/engine/       map, expiry, LRU
internal/aof/          log, recovery, compaction
internal/server/       TCP connections and command dispatch
internal/gateway/      HTTP API, limits, supervisor, static page
```

## Configuration

| Flag | Default | Meaning |
|---|---|---|
| `--addr` | `127.0.0.1:6379` | Listen address; local only by default |
| `--dir` | `./data` | Folder for the log; created if missing, but its parent must exist |
| `--fsync` | `everysec` | `always`, `everysec` or `no` |
| `--repair` | off | Remove damage in the middle of the log, after saving a copy; see [damaged logs](04-storage.md#damaged-logs) |
| `--maxmemory` | `0` | Limit for the estimated size of the data in bytes; 0 means no limit |
| `--maxclients` | `1000` | Extra connections are refused |

## Shutdown

On `SIGTERM` or `Ctrl+C` the server stops accepting connections, finishes running commands and sends their replies, flushes the log to disk and exits. Pipelined commands that have not started are dropped without a reply. Clients that are still busy after 10 seconds are disconnected. A second signal ends the process at once.

## Slow and stuck clients

- **Replies are sent before every wait for input.** Pipelined commands share one write, and a client never waits for a reply while the server waits for the rest of its next command.
- **A client that doesn't read its replies slows only itself.** The server stops reading its commands, and disconnects it after 30 seconds without progress.
- **The idle timeout covers a whole command,** so sending one byte at a time does not keep a connection alive.
