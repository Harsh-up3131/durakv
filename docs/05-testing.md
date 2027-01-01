# 5. Testing and benchmarks

## Tests

| Type | What it proves |
|---|---|
| Unit | Each command, limit and error behaves as documented |
| Race detector (`go test -race`) | No unsafe access between goroutines in the tested paths |
| Fuzzing | Random bytes never crash the RESP parser or log reader |
| Model | Random operations give the same results as a simple reference map |
| Integration | A real client gets correct replies over TCP |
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

### Compaction test

Copy the data folder before **every file operation** of a compaction, while clients change data. Each copy is what a crash at that moment would leave, and must give all data confirmed by then. A second test makes each operation fail in turn.

### Damaged log test

Take a valid log, cut it at **every byte position**, and recover each copy. Recovery must return exactly the complete records before the cut; a cut inside the header must give an empty store. A second test flips bytes and checks that the damage is detected.

`SIGKILL` does not simulate power loss, so these tests do not verify `fsync` behaviour.

## Benchmarks

Tool: `redis-benchmark`, which works because DuraKV speaks RESP.

```
redis-benchmark -p 6379 -t set,get -n 1000000 -c 50 -d 64 -r 100000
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

Not measured yet. This section is filled in during phase 6.
