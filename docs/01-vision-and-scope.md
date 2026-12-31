# 1. Vision and scope

## The idea

Most applications use a store like Redis without seeing what happens inside it. DuraKV is a small version built from scratch, to answer one question:

**How can a database answer from memory at high speed and still not lose data when it crashes?**

## Goals

1. **Correct:** a write confirmed to the client survives a crash, within the limits of the chosen durability setting.
2. **Understandable:** a reader can follow a request from the socket to the disk.
3. **Measured:** performance claims come from benchmarks that anyone can rerun.
4. **Demonstrable:** a visitor can try it in a browser and watch it recover from a crash.

## In scope

- String keys and values, with expiry
- Many clients connected at once
- Append-only log, recovery and compaction
- A memory limit with LRU eviction
- A public web demo

## Out of scope

| Left out | Why |
|---|---|
| Lists, hashes, sets | More commands, but few new ideas |
| Transactions and Lua scripts | Large features that don't serve the main question |
| Authentication and TLS in the engine | The port stays private; the public gateway handles access |
| Data larger than memory | Needs a different design (an LSM tree) |
| Replication and clustering | Possible future work, after version 1 |

## Success criteria for version 1

- [ ] `redis-cli` connects and every listed command works
- [ ] The crash test kills the server repeatedly during writes and never loses a confirmed write
- [ ] Memory use stays bounded when the memory limit is reached
- [ ] Benchmark results are published with the hardware and exact commands
- [ ] The demo is live over HTTPS and restarts itself after a crash or reboot
