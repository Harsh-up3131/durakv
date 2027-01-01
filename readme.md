# DuraKV

An in-memory key-value store that speaks the Redis protocol, logs every write to disk, and rebuilds its data after a crash. Built from scratch in Go to learn how databases like Redis work.

**[Try the live demo](https://durakv.onrender.com)**: save something, crash the server and watch your data come back. After a quiet time it needs about a minute to wake up.

[![The server is killed, comes back after a few milliseconds, and all keys are still there](docs/media/demo.gif)](https://durakv.onrender.com)

There is also a [short video](docs/media/demo.mp4) (27 seconds, no sound).

## What it does

- **Works with `redis-cli`** and other Redis clients, for [14 commands](docs/03-protocol.md#commands)
- **Keeps confirmed data after `kill -9`:** every change is in an append-only log with checksums before the reply is sent
- **Lets you choose the durability:** flush to disk on every write, every second, or when the system decides
- **Shrinks its log** while clients keep working
- **Stays within a memory limit** by removing the least recently used keys
- **Has a web demo** with a console, live stats, a manual and a button that kills the real server

It uses only Go's standard library.

## Try it

Needs Go and `redis-cli`. Port 6380 avoids a clash with a local Redis.

```
go run ./cmd/durakv --addr 127.0.0.1:6380
redis-cli -p 6380          # in a second terminal
```

Data is saved in `./data`. The [manual](https://durakv.onrender.com/manual) shows every feature with a command to try.

To run the web demo on your computer, build both programs. The gateway starts its own DuraKV:

```
go build -o bin/ ./cmd/...
bin/durakv-gateway
```

Open http://127.0.0.1:8080, save something and press **Crash server**.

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

## How it is tested

- **Crash test:** kills the real server again and again while clients write, then checks every confirmed change. CI runs 40 rounds for each durability setting.
- **Damaged logs:** the log is cut at every byte position, and recovery must return exactly the complete records.
- **Fuzzing:** random input for the protocol parser, the log reader and the rules of the demo.
- **Comparison with Redis:** in a one-time check, about 24,000 random commands gave the same replies.
- **The live demo** is checked every 6 hours.

More in [testing and benchmarks](docs/05-testing.md).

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

## License

DuraKV is released under the [MIT license](LICENSE). The two fonts of the demo page have [their own open license](internal/gateway/page/fonts/OFL.txt).
