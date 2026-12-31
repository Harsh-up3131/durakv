# 7. Roadmap

Each phase ends with something that works. A phase is complete only when its **Done when** line is true and the documents match the code.

| Phase | Result | Status |
|---|---|---|
| 0 | Documentation and decisions | Done |
| 1 | Engine in memory | In progress |
| 2 | Network server | Not started |
| 3 | Persistence and recovery | Not started |
| 4 | Expiry and eviction | Not started |
| 5 | Compaction | Not started |
| 6 | Hardening and benchmarks | Not started |
| 7 | Web demo | Not started |
| 8 | Deployment and presentation | Not started |

## Phase 0: Documentation
- [x] 0.1 Write the design documents
- [x] 0.2 Review them and accept or change each [decision](decisions.md)
- [x] 0.3 Create the Git repository

**Done when** every decision is marked Accepted.

## Phase 1: Engine in memory
- [x] 1.1 Install Go, create the module and set up CI
- [x] 1.2 `SET`, `GET`, `DEL`, `EXISTS` on a map
- [x] 1.3 `INCR` and the `NX`/`XX` options
- [ ] 1.4 Add the lock and test with many goroutines

**Done when** all tests pass with the race detector on.
**You learn:** maps, goroutines, mutexes, race conditions.

## Phase 2: Network server
- [ ] 2.1 TCP server that echoes bytes
- [ ] 2.2 RESP parser and writer, with fuzz tests
- [ ] 2.3 Connect parsed commands to the engine
- [ ] 2.4 Pipelining, size limits, timeouts and maximum clients
- [ ] 2.5 Graceful shutdown

**Done when** `redis-cli` can run every command built so far.
**You learn:** TCP streams, protocol design, buffering.

## Phase 3: Persistence and recovery
- [ ] 3.1 Encode and decode log records with checksums
- [ ] 3.2 Append before updating memory
- [ ] 3.3 Replay the log at startup
- [ ] 3.4 The three `fsync` settings
- [ ] 3.5 Damaged logs and write failures
- [ ] 3.6 Crash test

**Done when** the crash test and the every-byte cut test pass.
**You learn:** write-ahead logging, `fsync`, crash consistency.

## Phase 4: Expiry and eviction
- [ ] 4.1 `EX`, `PX`, `EXPIRE`, `TTL` and `PERSIST`, with a fake clock
- [ ] 4.2 Background expiry
- [ ] 4.3 Memory accounting and LRU list
- [ ] 4.4 Eviction, logged as `DEL`

**Done when** tracked memory stays under the limit during constant writes, and expiry stays correct across restarts.
**You learn:** linked lists, LRU, cache behaviour.

## Phase 5: Compaction
- [ ] 5.1 Write a compact copy of the data
- [ ] 5.2 Buffer changes made during compaction
- [ ] 5.3 Atomic file switch
- [ ] 5.4 Automatic trigger
- [ ] 5.5 Crash test during compaction

**Done when** the log shrinks under load and no confirmed write is lost.
**You learn:** background work, atomic file replacement.

## Phase 6: Hardening and benchmarks
- [ ] 6.1 `INFO` statistics and structured logs
- [ ] 6.2 Run the benchmark plan
- [ ] 6.3 Profile, fix one real bottleneck, and measure again
- [ ] 6.4 Publish the results

**Done when** the results section has numbers anyone can reproduce.
**You learn:** profiling, latency percentiles, honest measurement.

## Phase 7: Web demo
- [ ] 7.1 Gateway API with allowed commands and sessions
- [ ] 7.2 Rate limits and size limits
- [ ] 7.3 Process supervisor and crash button
- [ ] 7.4 Terminal and live stats page

**Done when** the crash demo works in a local browser and every listed protection is tested.
**You learn:** API design, process control, abuse prevention.

## Phase 8: Deployment and presentation
- [ ] 8.1 Dockerfile and Compose file
- [ ] 8.2 Image publishing from GitHub Actions
- [ ] 8.3 VM, domain and HTTPS
- [ ] 8.4 Monitoring and a reboot test
- [ ] 8.5 Demo GIF, short video and final readme

**Done when** all the release checks pass on the public link.
**You learn:** Linux, containers, HTTPS, releases.

## After version 1

Replication to a second server, group commit for faster `always` mode, snapshots for faster recovery.
