#!/usr/bin/env python3
"""Runs the benchmarks in docs/05-testing.md and prints Markdown tables.

Needs Go, redis-server, redis-benchmark and redis-cli. Nothing else should be
busy on the computer. Every test runs several times, alternating between the
servers, and the tables show medians.

    python3 bench/bench.py                       # everything, about 8 minutes
    python3 bench/bench.py --only fsync,clients  # some parts
    python3 bench/bench.py --json results.json   # also save every single run
"""
import argparse, csv, json, os, platform, re, shutil, socket, statistics
import subprocess, tempfile, threading, time

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
PORT = 6390
KEYS, SIZE = 100_000, 64
raw = []


def sh(*cmd):
    return subprocess.run(cmd, capture_output=True, text=True, cwd=ROOT).stdout.strip()


def call(*args, timeout=60):
    """Sends one command and returns the first line of the reply."""
    with socket.create_connection(("127.0.0.1", PORT), timeout=timeout) as s:
        s.sendall(b"*%d\r\n" % len(args) + b"".join(b"$%d\r\n%s\r\n" % (len(a), a.encode()) for a in args))
        return s.makefile("rb").readline()


class Server:
    """A server with its own data folder, which can be kept for a restart."""

    def __init__(self, name, fsync, folder=None):
        self.folder = folder or tempfile.mkdtemp(prefix="durakv-bench-")
        if name == "DuraKV":
            cmd = [BINARY, "--addr", f"127.0.0.1:{PORT}", "--dir", self.folder + "/data", "--fsync", fsync]
        else:
            cmd = ["redis-server", "--port", str(PORT), "--bind", "127.0.0.1", "--save", "",
                   "--appendonly", "yes", "--appendfsync", fsync, "--dir", self.folder]
        self.log = open(self.folder + "/log", "a+")
        started = time.perf_counter()
        self.process = subprocess.Popen(cmd, stdout=self.log, stderr=self.log)
        while True:
            try:
                if call("PING").startswith(b"+PONG"):
                    break
            except OSError:
                pass
            if self.process.poll() is not None:
                raise SystemExit(f"{name} did not start, see {self.folder}/log")
            time.sleep(0.001)
        self.ready_after = time.perf_counter() - started

    def stop(self, keep=False):
        self.process.terminate()
        self.process.wait()
        self.log.close()
        if not keep:
            shutil.rmtree(self.folder)

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.stop()


def benchmark(tests, requests, clients=50, pipeline=1, keys=KEYS, size=SIZE):
    """Runs redis-benchmark and returns {test: {rps, p50, p99, max}}."""
    out = sh("redis-benchmark", "-p", str(PORT), "-t", tests, "-n", str(requests), "-c", str(clients),
             "-P", str(pipeline), "-d", str(size), "-r", str(keys), "--csv")
    rows = [r for r in csv.reader(out.splitlines()) if len(r) == 8 and r[0] != "test"]
    if not rows:
        raise SystemExit("redis-benchmark gave no results")
    return {r[0]: {"rps": float(r[1]), "p50": float(r[4]), "p99": float(r[6]), "max": float(r[7])} for r in rows}


def compare(title, cases, repeat):
    """Runs each case on both servers and prints one table for each command."""
    results = {}
    for run in range(repeat):
        for label, fsync, tests, options in cases:
            for name in ("DuraKV", "Redis"):
                n = dict(options)
                requests = n.pop("requests")
                if isinstance(requests, dict):
                    requests = requests[name]
                with Server(name, fsync):
                    for test, values in benchmark(tests, requests, **n).items():
                        results.setdefault((test, label), {}).setdefault(name, []).append(values)
                        raw.append({"part": title, "case": label, "server": name, "test": test, "run": run, **values})
    for test in dict.fromkeys(t for t, _ in results):
        print(f"\n**{title}: `{test}`**\n")
        print("| | DuraKV/s | Redis/s | DuraKV p50 | Redis p50 | DuraKV p99 | Redis p99 |")
        print("|---|---|---|---|---|---|---|")
        for (t, label), by_server in results.items():
            if t == test:
                m = lambda name, key: statistics.median(v[key] for v in by_server[name])
                print(f"| {label} | {m('DuraKV', 'rps'):,.0f} | {m('Redis', 'rps'):,.0f} |"
                      f" {m('DuraKV', 'p50'):.2f} ms | {m('Redis', 'p50'):.2f} ms |"
                      f" {m('DuraKV', 'p99'):.2f} ms | {m('Redis', 'p99'):.2f} ms |", flush=True)


def fsync(repeat):
    slow = {"DuraKV": 1000, "Redis": 10_000}  # about the same time for both
    compare("Durability, 50 clients", [
        ("`no`", "no", "set", {"requests": 200_000}),
        ("`everysec`", "everysec", "set", {"requests": 200_000}),
        ("`always`", "always", "set", {"requests": slow}),
    ], repeat)


def clients(repeat):
    compare("Clients, `everysec`", [
        (f"{c} client{'s' if c > 1 else ''}", "everysec", "set,get", {"requests": 50_000 if c == 1 else 200_000, "clients": c})
        for c in (1, 10, 50, 200)
    ], repeat)


def pipeline(repeat):
    compare("Pipelining, 50 clients, `everysec`", [
        ("16 commands at once", "everysec", "set,get", {"requests": 1_000_000, "pipeline": 16}),
    ], repeat)


def compaction(repeat):
    """The same writes with and without compactions, started twice a second."""
    results = {False: [], True: []}
    for run in range(repeat):
        for compacting in results:
            with Server("DuraKV", "everysec") as s:
                done = threading.Event()

                def compact():
                    while not done.wait(0.5):
                        call("BGREWRITEAOF")

                thread = threading.Thread(target=compact)
                if compacting:
                    thread.start()
                values = benchmark("set", 400_000)["SET"]
                done.set()
                if compacting:
                    thread.join()
                values["compactions"] = open(s.folder + "/log").read().count("log compacted")
                results[compacting].append(values)
                raw.append({"part": "compaction", "case": compacting, "server": "DuraKV", "test": "SET", "run": run, **values})
    print("\n**Compaction, 50 clients, `everysec`: `SET`**\n")
    print("| | Compactions | DuraKV/s | p50 | p99 | longest |\n|---|---|---|---|---|---|")
    for compacting, runs in results.items():
        m = lambda key: statistics.median(v[key] for v in runs)
        print(f"| {'with' if compacting else 'without'} compaction | {m('compactions'):.0f} | {m('rps'):,.0f} |"
              f" {m('p50'):.2f} ms | {m('p99'):.2f} ms | {m('max'):.0f} ms |", flush=True)


def recovery(repeat):
    """Time from starting the process until it answers PING."""
    print("\n**Recovery, values of 64 bytes**\n\n| Records | Log | Ready after |\n|---|---|---|")
    for records in (100_000, 1_000_000, 3_000_000):
        s = Server("DuraKV", "no")
        # A huge range of keys makes nearly all of them different, so that the
        # log is not compacted.
        benchmark("set", records, pipeline=50, keys=10**11)
        s.stop(keep=True)
        size = os.path.getsize(s.folder + "/data/durakv.aof")
        times = []
        for run in range(repeat):
            s = Server("DuraKV", "no", s.folder)
            times.append(s.ready_after)
            raw.append({"part": "recovery", "case": records, "server": "DuraKV", "run": run, "seconds": s.ready_after})
            s.stop(keep=True)
        shutil.rmtree(s.folder)
        print(f"| {records:,} | {size / 1e6:,.0f} MB | {statistics.median(times):.2f} s |", flush=True)


def machine():
    if platform.system() == "Darwin":
        cpu, memory = sh("sysctl", "-n", "machdep.cpu.brand_string"), int(sh("sysctl", "-n", "hw.memsize"))
        system = "macOS " + platform.mac_ver()[0]
    else:
        cpu = re.search(r"model name\s*: (.*)", open("/proc/cpuinfo").read()).group(1)
        memory = os.sysconf("SC_PAGE_SIZE") * os.sysconf("SC_PHYS_PAGES")
        system = "Linux " + platform.release()
    redis = re.search(r"v=(\S+)", sh("redis-server", "--version")).group(1)
    changed = " with local changes" if sh("git", "status", "--porcelain", "--", "*.go", "go.mod") else ""
    return (f"{cpu}, {os.cpu_count()} cores, {memory / 2**30:.0f} GB memory, {system}, {sh('go', 'env', 'GOVERSION')},"
            f" Redis {redis}, DuraKV commit {sh('git', 'rev-parse', '--short', 'HEAD')}{changed}")


if __name__ == "__main__":
    parts = {f.__name__: f for f in (fsync, clients, pipeline, compaction, recovery)}
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--only", default=",".join(parts), help="parts to run, of: " + ", ".join(parts))
    parser.add_argument("--repeat", type=int, default=5)
    parser.add_argument("--json", help="file for the results of every run")
    args = parser.parse_args()
    with tempfile.TemporaryDirectory() as build:
        BINARY = build + "/durakv"
        subprocess.run(["go", "build", "-o", BINARY, "./cmd/durakv"], cwd=ROOT, check=True)
        about = machine()
        print(about + f". Median of {args.repeat} runs.")
        for name in args.only.split(","):
            parts[name](args.repeat)
        if args.json:
            with open(args.json, "w") as f:
                json.dump({"machine": about, "runs": raw}, f, indent=1)
