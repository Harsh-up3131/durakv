# Decision log

Each entry records what was chosen, what was rejected and what it costs. If a decision changes, add a new entry and mark the old one as replaced, so the history stays visible.

**Status:** D1 to D10 were reviewed and accepted on 1 January 2027 (step 0.2). Later entries say when they were added.

| # | Decision | Status |
|---|---|---|
| D1 | Go | Accepted |
| D2 | In-memory data with a log on disk | Accepted |
| D3 | Redis protocol (RESP2) | Accepted |
| D4 | One mutex around the engine | Accepted |
| D5 | Custom binary log with checksums | Accepted |
| D6 | `everysec` as the default durability | Accepted |
| D7 | Exact LRU | Accepted |
| D8 | Compaction in the background | Accepted |
| D9 | Separate gateway for the web demo | Accepted |
| D10 | One free VM for everything | Replaced by [D14](#d14-host-the-demo-on-renders-free-plan) |
| D11 | Copy changes made during compaction from the old log | Accepted |
| D12 | Start compaction based on the size of the data | Accepted |
| D13 | Save waiting commands in one write | Accepted |
| D14 | Host the demo on Render's free plan | Accepted |

## D1: Go
- **Rejected:** Rust and C++ (more control, but a longer learning curve); Node.js and Python (quicker to start, but less control over memory and parallel work).
- **Why:** strong standard library for networking, simple concurrency, a built-in race detector and fuzzing, and a single binary to deploy.
- **Cost:** garbage collection can cause small latency spikes and uses extra memory.

## D2: In-memory data with a log on disk
- **Rejected:** an LSM tree as in RocksDB. It supports data larger than memory, but needs sorted files, indexes and multi-level compaction.
- **Why:** it teaches durability, recovery and concurrency with fewer parts.
- **Cost:** all data must fit in memory, and startup replays the log.

## D3: Redis protocol (RESP2)
- **Rejected:** a custom text protocol (needs its own client and tools); HTTP (more overhead per command).
- **Why:** `redis-cli`, `redis-benchmark` and existing client libraries work immediately.
- **Cost:** command behaviour has to match what Redis users expect.

## D4: One mutex around the engine
- **Rejected:** a read-write lock (`GET` updates LRU order, so it isn't a pure read); splitting the data into shards (faster on many cores, but complicates log order and memory limits).
- **Why:** it is easy to reason about, and it keeps log order equal to the order of changes.
- **Cost:** commands run one at a time, and `always` mode holds the lock during `fsync`.
- **Revisited in phase 6:** profiling showed that the lock was the main bottleneck for writes. [D13](#d13-save-waiting-commands-in-one-write) keeps the lock but uses it for many commands at once.

## D5: Custom binary log with checksums
- **Rejected:** logging raw RESP commands, as the Redis append-only file does (easy to read, but has no per-record checksum); using SQLite (hides what this project is meant to teach).
- **Why:** damaged records are detected instead of loaded.
- **Cost:** the file isn't readable by eye.

## D6: `everysec` as the default durability
- **Rejected:** `always` as the default (slowest); `no` (loss after a power failure has no clear bound).
- **Why:** it survives process crashes and limits power-failure loss to about a second.
- **Cost:** that second can be lost. Users who can't accept this choose `always`.

## D7: Exact LRU
- **Rejected:** sampled LRU, as in Redis (less memory per key, but approximate); LFU (tracks popularity, but is more complex).
- **Why:** a map with a linked list is precise, O(1) and easy to test.
- **Cost:** two extra pointers per key, and every read changes shared state.

## D8: Compaction in the background
- **Rejected:** stopping all clients during compaction (simpler, but pauses grow with data size); forking the process as Redis does (not practical in Go's multi-threaded runtime).
- **Why:** clients keep working, with only short pauses.
- **Cost:** changes made during compaction must be merged correctly. See [D11](#d11-copy-changes-made-during-compaction-from-the-old-log) for how.

## D9: Separate gateway for the web demo
- **Rejected:** HTTP inside the database (mixes demo code with the engine); exposing the database port (unsafe).
- **Why:** the engine stays small, and all public limits live in one place.
- **Cost:** a second program to build and one more step per request.

## D10: One free VM for everything
- **Rejected:** Vercel or Netlify (functions don't suit a long-running process with a disk); Render's free tier (sleeps, no persistent disk); Oracle's free tier (idle VMs may be reclaimed).
- **Why:** Google's e2-micro is always on and includes persistent disk.
- **Cost:** we maintain the server, it has only 1 GB of memory, and the free regions are all in the US.

## D11: Copy changes made during compaction from the old log
Added in phase 5. It replaces the memory buffer in the first design.
- **Rejected:** keeping the changes in a buffer as well. It can grow without limit while clients write, and all of it must be written during the final pause.
- **Why:** the changes are already in the old log, in the right order. Most can be copied before the pause.
- **Cost:** the old log must be readable while it is being written to.

## D12: Start compaction based on the size of the data
Added in phase 5. It replaces "twice the size after the last compaction".
- **Rejected:** comparing with the size after the last compaction. That number is lost at a restart, and is wrong after many keys are deleted.
- **Why:** the engine already counts the bytes of its data, so it knows exactly how small the log could be.
- **Cost:** none that we know of.

## D13: Save waiting commands in one write
Added in phase 6, after [measuring](05-testing.md#the-bottleneck-that-was-fixed).
- **Rejected:** releasing the lock before the changes are saved, and delaying only the replies. Other clients could then read a value that is lost in a crash, and a failed write could not be undone. Splitting the data into shards would not reduce the number of disk flushes.
- **Why:** commands that arrive during a write wait anyway. One of them now runs all of them and logs the changes together. The lock is held until they are saved, so nobody sees a change that isn't.
- **Cost:** memory changes before the log does, so a failed write must be undone exactly. Reads still wait while a batch is saved, which takes milliseconds with `always`.

## D14: Host the demo on Render's free plan
Added in phase 8. It replaces [D10](#d10-one-free-vm-for-everything).
- **Rejected:** Google's e2-micro. Its [price list](https://cloud.google.com/vpc/network-pricing) charges $0.005 an hour for the public address, about $3.65 a month, and other Google pages disagree about that. Oracle's free tier may take back idle servers. Hugging Face needs a paid plan for Docker.
- **Why:** the demo must never cost anything. Without a payment card, Render suspends the service instead of charging.
- **Cost:** the first visitor after a quiet time waits about a minute, and keys don't survive a restart of the whole service. Keys live for 10 minutes at most, so the second matters little.
