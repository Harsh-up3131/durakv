# 5. Testing and benchmarks

## Tests

| Type | What it proves |
|---|---|
| Unit | Each command, limit and error behaves as documented |
| Race detector (`go test -race`) | No unsafe access between goroutines in the tested paths |
| Fuzzing | Random bytes never crash the RESP parser or log reader, and no random command gets past the rules of the web demo |
| Model | Random operations give the same results as a simple reference map |
| Integration | A real client gets correct replies over TCP |
| Browser | The page works in a real Chrome, and text from visitors never runs as a script |
| Docker | The whole demo works over HTTPS, and keeps its data when the containers are killed or replaced |
| Crash | Confirmed writes survive `SIGKILL` |

Time-based tests use a fake clock instead of sleeping, so they are fast and repeatable.

### Crash test

1. Start the real server, as a separate process, with an empty folder.
2. Several clients change their own keys with `SET`, `INCR`, `DEL`, `EXPIRE` and `PERSIST`, and remember each change **confirmed by the server**.
3. Send `SIGKILL` at a random moment.
4. In some rounds, restart and kill it again while it loads the data.
5. Restart, then check every key: confirmed changes are present, deleted keys stay deleted, expiries are kept, and there are no extra keys.
6. Repeat many times for each `--fsync` setting. Another client compacts the log all the time, so some crashes come in the middle of that.

```
go test -race -run TestCrash ./cmd/durakv -crash.rounds 40
```

A write in progress at the kill may or may not be present; both are correct because it was never confirmed.

### Browser test

Needs Chrome and Node 22 or later, and no packages. It uses its own browser profile and data folder.

```
go build -o bin/ ./cmd/... && node internal/gateway/browser_test.mjs bin
```

It types commands, tries to inject a script, measures the contrast of all text in light and dark, crashes the server and checks that the keys are back.

The GIF and video in the readme are recorded from the real page with `node docs/media/record.mjs`, after the same build. This also needs `ffmpeg`.

### Compaction test

Copy the data folder before **every file operation** of a compaction, while clients change data. Each copy is what a crash at that moment would leave, and must give all data confirmed by then. A second test makes each operation fail in turn.

### Damaged log test

Take a valid log, cut it at **every byte position**, and recover each copy. Recovery must return exactly the complete records before the cut; a cut inside the header must give an empty store. A second test flips bytes and checks that the damage is detected.

`SIGKILL` does not simulate power loss, so these tests do not verify `fsync` behaviour.

## Benchmarks

Tool: `redis-benchmark`, which works because DuraKV speaks RESP. One script runs everything on DuraKV and Redis in turn, and prints the tables below:

```
python3 bench/bench.py
```

| Question | Compare |
|---|---|
| What does durability cost? | `always`, `everysec`, `no` |
| How does it handle more clients? | 1, 10, 50, 200 connections |
| What does pipelining gain? | `-P 1` and `-P 16` |
| How long is recovery? | Logs of several sizes |
| Does compaction cause pauses? | p99 latency with and without it |
| How far is it from Redis? | Same machine, equivalent settings |

Rules:

- Record CPU, memory, disk, OS, Go version, commit and exact command.
- Run each test at least five times and report the median.
- Report p50 and p99 latency, not only throughput.
- State that client and server shared a machine, if they did.
- Do not benchmark on the free demo server; shared hardware gives noisy results.

## Results

Measured on 1 January 2027. Apple M4 with 10 cores (4 fast, 6 efficient), 16 GB memory, internal SSD, macOS 26.6.2, Go 1.27.5, Redis 8.12.2, DuraKV commit `67e5e86`. Values of 64 bytes, 100,000 possible keys, median of 5 runs. **Client and server shared the machine,** and a normal desktop was open. Redis used its append-only file with the same `fsync` setting. Every single run is in [bench/results](../bench/results).

### What they show

- **Without pipelining, DuraKV reaches 63% to 95% of Redis's speed** with `everysec`. `redis-benchmark` uses one thread, so with Redis the client is probably part of the limit.
- **With `always`, DuraKV is level with Redis:** 6,579 and 6,270 writes per second. Both save the changes of many clients with one flush.
- **Redis is clearly better with pipelining,** by about 1.7 times for `SET` and 2 times for `GET`, and its slowest 1% of requests (p99) are faster in every test.
- **Compaction hardly matters:** the p99 stays about the same, and the longest wait goes from 6 to 17 ms.
- **Recovery** reads about 190 to 250 MB of log per second.

**Durability, 50 clients: `SET`**

| | DuraKV/s | Redis/s | DuraKV p50 | Redis p50 | DuraKV p99 | Redis p99 |
|---|---|---|---|---|---|---|
| `no` | 94,162 | 140,944 | 0.29 ms | 0.21 ms | 1.04 ms | 0.35 ms |
| `everysec` | 96,899 | 141,243 | 0.29 ms | 0.20 ms | 1.05 ms | 0.34 ms |
| `always` | 6,579 | 6,270 | 7.04 ms | 7.86 ms | 11.82 ms | 10.10 ms |

**Clients, `everysec`: `SET`**

| | DuraKV/s | Redis/s | DuraKV p50 | Redis p50 | DuraKV p99 | Redis p99 |
|---|---|---|---|---|---|---|
| 1 client | 28,011 | 31,114 | 0.03 ms | 0.03 ms | 0.07 ms | 0.04 ms |
| 10 clients | 84,246 | 134,138 | 0.09 ms | 0.06 ms | 0.25 ms | 0.10 ms |
| 50 clients | 95,193 | 139,860 | 0.29 ms | 0.20 ms | 1.13 ms | 0.42 ms |
| 200 clients | 97,895 | 123,381 | 1.01 ms | 0.77 ms | 2.97 ms | 1.89 ms |

**Clients, `everysec`: `GET`**

| | DuraKV/s | Redis/s | DuraKV p50 | Redis p50 | DuraKV p99 | Redis p99 |
|---|---|---|---|---|---|---|
| 1 client | 35,186 | 36,900 | 0.02 ms | 0.02 ms | 0.05 ms | 0.03 ms |
| 10 clients | 101,471 | 138,313 | 0.06 ms | 0.05 ms | 0.17 ms | 0.08 ms |
| 50 clients | 100,908 | 137,268 | 0.26 ms | 0.19 ms | 0.88 ms | 0.29 ms |
| 200 clients | 97,895 | 124,533 | 1.02 ms | 0.74 ms | 3.11 ms | 1.29 ms |

**Pipelining, 50 clients, `everysec`: `SET`**

| | DuraKV/s | Redis/s | DuraKV p50 | Redis p50 | DuraKV p99 | Redis p99 |
|---|---|---|---|---|---|---|
| 16 commands at once | 356,252 | 615,385 | 1.79 ms | 1.16 ms | 4.78 ms | 1.99 ms |

**Pipelining, 50 clients, `everysec`: `GET`**

| | DuraKV/s | Redis/s | DuraKV p50 | Redis p50 | DuraKV p99 | Redis p99 |
|---|---|---|---|---|---|---|
| 16 commands at once | 664,452 | 1,340,483 | 0.73 ms | 0.49 ms | 3.86 ms | 0.78 ms |

**Compaction, 50 clients, `everysec`: `SET`**

| | Compactions | DuraKV/s | p50 | p99 | longest |
|---|---|---|---|---|---|
| without compaction | 0 | 85,106 | 0.31 ms | 1.29 ms | 6 ms |
| with compaction | 9 | 83,998 | 0.30 ms | 1.37 ms | 17 ms |

**Recovery, values of 64 bytes** (from starting the process to the first reply)

| Records | Log | Ready after |
|---|---|---|
| 100,000 | 10 MB | 0.04 s |
| 1,000,000 | 101 MB | 0.41 s |
| 3,000,000 | 303 MB | 1.61 s |

### The bottleneck that was fixed

The first measurements showed only 262 writes per second with `always`. A profile showed that over 99% of all waiting for locks was for the engine's lock, which each writer held during its own disk write. Now, commands that wait are saved together in one write; see [D13](decisions.md#d13-save-waiting-commands-in-one-write).

| `SET`, 50 clients | Before | After | |
|---|---|---|---|
| `always` | 262/s | 6,579/s | **25 times faster** |
| `always`, p50 | 197 ms | 7 ms | |
| `everysec` | 75,672/s | 96,899/s | 28% faster |
| `everysec`, p99 | 2.13 ms | 1.05 ms | half |
| `everysec`, 16 at once | 174,948/s | 356,252/s | 2 times faster |

Reads should not change. In a direct comparison of 7 alternating runs, pipelined `GET` had a 5% lower median after the change, but the runs varied by more than that, so this is not a clear result.
