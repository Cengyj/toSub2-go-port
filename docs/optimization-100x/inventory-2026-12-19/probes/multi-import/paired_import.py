#!/usr/bin/env python3
"""Alternate two independent cumulative-import processes under one POSIX file lock."""
import argparse
from contextlib import contextmanager, ExitStack
import fcntl
import hashlib
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import time

from multi_import import HERE, MIB, build, rss


def emit(out, row):
    out.write(json.dumps(row, separators=(",", ":")) + "\n")
    out.flush()


class GroupLock:
    def __init__(self, file):
        self.fp = file
        self.start = time.monotonic()
        self.wait = 0.0
        self.acquisitions = 0

    def clock(self):
        return dict(wall_seconds=round(time.monotonic() - self.start, 6),
                    lock_wait_seconds=round(self.wait, 6), lock_groups=self.acquisitions)

    @contextmanager
    def hold(self):
        queued = time.monotonic()
        fcntl.flock(self.fp, fcntl.LOCK_EX)
        self.wait += time.monotonic() - queued
        self.acquisitions += 1
        try:
            yield
        finally:
            fcntl.flock(self.fp, fcntl.LOCK_UN)


class Side:
    def __init__(self, tag, args, lock, files, work, out):
        self.tag, self.args, self.lock, self.work, self.out = tag, args, lock, work, out
        self.meta = dict(schema=1, variant=tag, target=args.target, batch_size=args.batch,
                         platform=sys.platform, procs=args.procs, gogc=100, paired=True)
        self.count = 0
        self.checks, self.times = [], []
        self.stopped, self.done, self.proc = False, None, None
        work.mkdir(mode=0o700)
        self.binary, self.env = build(getattr(args, tag), work, files, args.procs)
        self.env.update(MULTI_IMPORT_SANDBOX="yes", AUDIT_SIZE=str(args.target), AUDIT_WIDTH=str(args.batch),
                        AUDIT_MARKS=",".join(map(str, args.marks)))
        self.sha = hashlib.sha256(self.binary.read_bytes()).hexdigest()

    def record(self, row):
        emit(self.out, dict(self.meta, **row, **self.lock.clock(), free_bytes=shutil.disk_usage(self.work).free))

    def read(self):
        for line in self.proc.stdout:
            if line.startswith("CUMULATIVE "):
                return json.loads(line.split(" ", 1)[1])
            print(self.tag, line.rstrip(), file=sys.stderr, flush=True)
        raise RuntimeError(self.tag + " test exited before its boundary")

    def reply(self, value="!"):
        if self.stopped:
            os.kill(self.proc.pid, signal.SIGCONT)
            self.stopped = False
        self.proc.stdin.write(value)
        self.proc.stdin.flush()

    def park(self):
        # The Go test already awaits an explicit byte at 'ready' or 'done'.
        # Also suspend idle runtime work (including Go's periodic GC) before
        # granting the other process or releasing the shared measurement lock.
        os.kill(self.proc.pid, signal.SIGSTOP)
        pid, status = os.waitpid(self.proc.pid, os.WUNTRACED)
        if pid != self.proc.pid or not os.WIFSTOPPED(status):
            self.proc.returncode = os.waitstatus_to_exitcode(status)
            raise RuntimeError(self.tag + " failed to park")
        self.stopped = True

    def start(self, initial):
        args = self.args
        self.record(dict(stage="start", marks=args.marks, start_epoch=time.time(), binary_sha256=self.sha,
                         seconds=args.seconds, reserve_mib=args.reserve_mib, max_growth_mib=args.max_growth_mib,
                         volume_free_start=initial))
        cmd = [str(self.binary), "-test.run=^TestCumulativeInventoryImport$", "-test.v",
               "-test.parallel=1", "-test.timeout=0"]
        self.proc = subprocess.Popen(cmd, cwd=self.work, env=self.env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                     stderr=subprocess.STDOUT, text=True, bufsize=1)
        controls = self.read()
        if (controls["stage"] != "controls" or controls["accepted_boundary_requests"] != 2
                or controls["rejected_over_limit"] != 2 or controls["total"] != 0):
            raise ValueError("missing boundary checks")
        self.record(dict(controls, rss_bytes=rss(self.proc.pid)))
        self.reply()
        if self.read() != {"stage": "ready", "total": 0}:
            raise ValueError("missing initial admission gate")
        self.park()

    def advance(self, pair, order, stop=False):
        if self.done is not None or not self.stopped:
            raise ValueError("invalid worker admission")
        self.reply("." if stop else "!")
        batch = None
        while True:
            row = self.read()
            stage = row["stage"]
            if stage == "ready":
                if row["total"] != self.count or stop or batch is None or self.count >= self.args.target:
                    raise ValueError("unexpected admission gate")
                break
            row.update(rss_bytes=rss(self.proc.pid), pair=pair, order=order)
            if stage == "batch":
                if stop or batch is not None:
                    raise ValueError("extra import")
                self.count += self.args.batch
                if (row["total"] != self.count or row["rows"] != self.args.batch or row["seals_total"] != self.count
                        or row["http_calls"] or row["batch"] != pair):
                    raise ValueError("unexpected count, seal or network activity")
                self.times.append(row["elapsed_ns"])
                batch = row
            elif stage == "checkpoint":
                if (row["total"] != self.count or row["public_verified"] != self.count
                        or row["journals_verified"] != self.count or row["replay_seals"] or row["replay_opens"]):
                    raise ValueError("invalid checkpoint")
                self.checks.append(self.count)
            elif stage == "done":
                if (self.count != row["total"] or self.count != row["verified_total"] or row["http_calls"]
                        or row["complete"] != (self.count == self.args.target)
                        or row["seals_total"] != self.count or row["elapsed_ns_total"] != sum(self.times)
                        or not stop and (batch is None or self.count != self.args.target)):
                    raise ValueError("missing or inconsistent completion")
                self.done = row
                break
            else:
                raise ValueError("unexpected stage")
            self.record(row)
            self.reply()
        expected = {m for m in self.args.marks if m <= self.count}
        if stop and self.count:
            expected.add(self.count)
        if self.checks != sorted(expected):
            raise ValueError("incomplete milestone verification")
        self.park()
        return batch

    def close(self):
        if self.done is None or not self.stopped:
            raise ValueError("test ended before verification")
        self.reply()
        for line in self.proc.stdout:
            print(self.tag, line.rstrip(), file=sys.stderr, flush=True)
        if self.proc.wait():
            raise RuntimeError(self.tag + " failed during cleanup")

    def abort(self):
        if self.proc is not None and self.proc.poll() is None:
            self.proc.kill()
            self.proc.wait()

    def commit(self, reason):
        self.done.update(stop_reason=reason, identity_checks=self.checks)
        if self.times:
            times = sorted(self.times)
            self.done.update(batch_percentiles_ns={str(p): times[(p * len(times) + 99) // 100 - 1] for p in (50, 95, 99)},
                             rows_per_import_second=round(self.count * 1e9 / sum(times), 6))
        self.record(self.done)


def budget(a, elapsed, initial, free, reserve):
    # Admit the whole pair or neither worker. A pair that has started always
    # finishes. Keep a conservative estimate until actual per-side costs exist.
    if a.seconds and elapsed + reserve > a.seconds:
        return "seconds"
    headroom = 2 * a.batch * (128 << 10)
    if free < a.reserve_mib * MIB + headroom:
        return "free_space"
    if a.max_growth_mib and initial - free + headroom > a.max_growth_mib * MIB:
        return "volume_growth"
    return ""


def run(a):
    workers = []
    temp, saved = None, False
    with ExitStack() as stack:
        lock = GroupLock(stack.enter_context(a.lock.open("a")))
        try:
            with lock.hold():
                a.output_dir.mkdir(mode=0o700, parents=True, exist_ok=False)
                def result(tag):
                    return stack.enter_context((a.output_dir / (tag + ".jsonl")).open("x", encoding="utf-8"))
                pairs = result("pairs")
                temp = tempfile.TemporaryDirectory(prefix="isolated-pair-", dir=a.output_dir)
                work = Path(temp.name)
                shared = work / "shared.go"
                shared.write_text((a.probes / "shared.gotxt").read_text().replace("package audit", "package inventory", 1))
                files = {"inventory/zz_cumulative_common_test.go": shared,
                         "inventory/zz_cumulative_input_test.go": a.probes / "inventory_write.gotxt",
                         "inventory/zz_cumulative_test.go": HERE / "inventory_multi_import.gotxt"}
                for tag in ("before", "after"):
                    workers.append(Side(tag, a, lock, files, work / tag, result(tag)))
                initial = shutil.disk_usage(work).free
                for w in workers:
                    w.start(initial)
                emit(pairs, dict(stage="start", target=a.target, batch_size=a.batch, marks=a.marks,
                                 seconds=a.seconds, procs=a.procs, per_batch_reserve_seconds=a.batch_seconds,
                                 volume_free_start=initial, **lock.clock()))
            reason, completed = "", 0
            reserve = 2 * a.batch_seconds
            while completed < a.target:
                # A new flock acquisition for each entire pair gives queued
                # independent work a chance to obtain exactly the same lock.
                time.sleep(0.05)
                with lock.hold():
                    pair = completed // a.batch + 1
                    ordered = workers if pair % 2 else workers[::-1]
                    order = "AB" if pair % 2 else "BA"
                    free = shutil.disk_usage(work).free
                    reason = budget(a, time.monotonic() - lock.start, initial, free, reserve)
                    if reason:
                        for w in ordered:
                            w.advance(pair - 1, "stop", stop=True)
                        break
                    started = time.monotonic()
                    measured = {}
                    for w in ordered:
                        row = w.advance(pair, order)
                        measured[w.tag] = dict(elapsed_ns=row["elapsed_ns"], input_bytes=row["input_bytes"])
                        print("paired", pair, order, w.tag, w.count, round(row["elapsed_ns"] / 1e6, 3), "ms", flush=True)
                    completed += a.batch
                    if (any(w.count != completed for w in workers)
                            or measured["before"]["input_bytes"] != measured["after"]["input_bytes"]):
                        raise RuntimeError("unequal workload at pair boundary")
                    duration = time.monotonic() - started
                    reserve = max(2 * a.batch_seconds, 1.15 * duration)
                    emit(pairs, dict(stage="pair", pair=pair, order=order, total=completed, **measured,
                                     pair_active_seconds=round(duration, 6), **lock.clock()))
            with lock.hold():
                for w in workers:
                    w.close()
                # Go has removed both inventories. Erase the binaries and overlays
                # before publishing either completion marker.
                temp.cleanup()
                temp = None
                for w in workers:
                    w.work = a.output_dir
                    w.commit(reason or "target")
                emit(pairs, dict(stage="done", total=completed, verified_total=completed, pairs=completed // a.batch,
                                 stop_reason=reason or "target", complete=completed == a.target,
                                 before_import_ns=sum(workers[0].times), after_import_ns=sum(workers[1].times),
                                 **lock.clock()))
                print("paired done", completed, reason or "target", lock.clock(), flush=True)
                saved = True
        finally:
            if not saved:
                with lock.hold():
                    for w in workers:
                        w.abort()
                    if temp is not None:
                        temp.cleanup()


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--before", type=Path, required=True)
    p.add_argument("--after", type=Path, required=True)
    p.add_argument("--probes", type=Path, default=HERE if (HERE / "shared.gotxt").exists() else HERE.parent)
    p.add_argument("--lock", type=Path, required=True)
    p.add_argument("--output-dir", type=Path, required=True)
    p.add_argument("--target", type=int, required=True)
    p.add_argument("--batch", type=int, default=1000)
    p.add_argument("--marks", default="")
    p.add_argument("--seconds", type=int, default=0)
    p.add_argument("--reserve-mib", type=int, default=4096)
    p.add_argument("--max-growth-mib", type=int, default=0)
    p.add_argument("--batch-seconds", type=float, help="minimum soft time reserve per side")
    p.add_argument("--procs", type=int, default=int(os.environ.get("GOMAXPROCS", "4")))
    a = p.parse_args()
    if (sys.platform not in ("darwin", "linux") or not 1 <= a.procs <= 64 or not 1 <= a.batch <= 2000
            or not a.batch <= a.target <= 1000000 or a.target % a.batch
            or min(a.seconds, a.reserve_mib, a.max_growth_mib) < 0 or a.batch_seconds is not None and a.batch_seconds <= 0):
        p.error("require macOS/Linux, complete legal batches and valid budgets")
    if a.batch_seconds is None:
        a.batch_seconds = a.batch * 0.08
    try:
        marks = {int(x) for x in a.marks.split(",")} if a.marks else set()
    except ValueError:
        p.error("invalid checkpoint")
    if any(x < a.batch or x > a.target or x % a.batch for x in marks):
        p.error("each checkpoint must be a complete batch")
    a.marks = sorted(marks | {x for x in (100, 1000, 10000, 100000, a.target) if x <= a.target and x % a.batch == 0})
    a.before, a.after, a.probes = a.before.resolve(), a.after.resolve(), a.probes.resolve()
    a.lock, a.output_dir = a.lock.resolve(), a.output_dir.resolve()
    if any(root == dst or root in dst.parents for root in [a.before, a.after] for dst in [a.output_dir, a.lock]):
        p.error("put lock and results outside both trees")
    os.umask(0o077)
    run(a)


if __name__ == "__main__":
    main()
