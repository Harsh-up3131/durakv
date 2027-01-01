# DuraKV

An in-memory key-value store that speaks the Redis protocol, logs every write to disk, and rebuilds its data after a crash. Built from scratch in Go to learn how databases like Redis work.

> **Status: phase 6 of 8 done.** `redis-cli` can use the basic commands, and data survives a restart or `kill -9`. A record cut off by a crash is removed automatically. Keys can expire, and `--maxmemory` evicts the least recently used ones. The log is compacted while the server runs. `INFO` shows statistics. The API of the web demo works, including its crash button; the page comes next. Progress is tracked in the [roadmap](docs/07-roadmap.md).

## Try it

Needs Go and `redis-cli`. Port 6380 avoids a clash with a local Redis.

```
go run ./cmd/durakv --addr 127.0.0.1:6380
redis-cli -p 6380          # in a second terminal
```

Working now: `PING`, `ECHO`, `SET` (with `EX`, `PX`, `NX` or `XX`), `GET`, `DEL`, `EXISTS`, `INCR`, `EXPIRE`, `TTL`, `PERSIST`, `DBSIZE`, `BGREWRITEAOF`, `INFO`. Data is saved in `./data`; `--fsync always`, `everysec` or `no` sets how safely.

To try the web demo's API, build both programs. The gateway starts its own DuraKV:

```
go build -o bin/ ./cmd/...
bin/durakv-gateway
```

Then, in a second terminal, save something, crash the server and read it back:

```
curl -b /tmp/jar -c /tmp/jar 127.0.0.1:8080/api/command -d '{"command": "SET name DuraKV"}'
curl -X POST 127.0.0.1:8080/api/crash
curl -b /tmp/jar -c /tmp/jar 127.0.0.1:8080/api/command -d '{"command": "GET name"}'
```

The `jar` file keeps your session cookie. Without it, every request is a new visitor.

## Planned features

- Works with `redis-cli` (a subset of the RESP2 protocol)
- `GET`, `SET`, `DEL`, `INCR`, expiry and more ([full list](docs/03-protocol.md))
- Append-only log with checksums and crash recovery
- Configurable durability: flush to disk on every write, every second, or when the OS decides
- LRU eviction under a memory limit
- Log compaction while the server keeps running
- A web demo with a terminal, live stats and a "crash server" button

## How it works

```
redis-cli ──TCP──► connection handler ──► command parser ──► engine
                                                              │
                                              1. append to log on disk
                                              2. update in-memory map
                                              3. reply to client
```

Reads come from memory. After a restart, DuraKV replays the log to rebuild the map. See [architecture](docs/02-architecture.md).

## Performance

`SET` with 50 clients on an Apple M4, client and server on the same machine, median of 5 runs:

| Flush to disk | DuraKV | Redis 8.12.2 |
|---|---|---|
| every second (default) | 96,899/s | 141,243/s |
| on every write | 6,579/s | 6,270/s |

Redis is clearly faster with pipelining. See [all results](docs/05-testing.md#results) and how to repeat them.

## Documentation

| Document | What it answers |
|---|---|
| [1. Vision and scope](docs/01-vision-and-scope.md) | Why does this exist, and what is left out? |
| [2. Architecture](docs/02-architecture.md) | What are the parts, and how does a request flow through them? |
| [3. Protocol and commands](docs/03-protocol.md) | What can a client send, and what comes back? |
| [4. Storage and recovery](docs/04-storage.md) | How does data survive a crash? |
| [5. Testing and benchmarks](docs/05-testing.md) | How do we know it works, and how fast is it? |
| [6. Demo and deployment](docs/06-deployment.md) | How does it run in public, for free, safely? |
| [7. Roadmap](docs/07-roadmap.md) | What gets built, in what order? |
| [Decision log](docs/decisions.md) | Why was each technical choice made? |

## Limitations

DuraKV is a learning project, not a replacement for Redis. It runs on a single machine, all data must fit in memory, and it has no authentication, so its port must never be exposed to the internet.
