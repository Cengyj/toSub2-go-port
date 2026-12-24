"""Offline checks only. All altered captures live in disposable directories."""
from contextlib import redirect_stdout
import gzip
import io
import json
import os
from pathlib import Path
import shutil
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import archive
import held
import soak_summary as soak
from test_steady_report import write_trial
from variants import isolated_env

ROOT = Path(__file__).resolve().parent


class ArchiveChecks(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

    def test_published_tables(self):
        followup = any((ROOT / "raw").glob("small-*"))
        output = self.root / "tables"
        opts = SimpleNamespace(root=ROOT, collect=None, with_followup=followup, out=output)
        with redirect_stdout(io.StringIO()):
            archive.run(opts, soak)
        self.assertEqual(len(archive.files(output)), 25 if followup else 16)
        with self.assertRaisesRegex(ValueError, "new output"):
            archive.run(opts, soak)

    def test_exact_capture_matrix(self):
        for extra, wanted in [(False, (102, 143200)), (True, (162, 191000))]:
            plan = list(archive.batches(extra))
            counts = [len(set(b.process_names())) for b in plan]
            self.assertEqual((sum(counts), sum(n * b.cycles * 2 for b, n in zip(plan, counts))), wanted)
        for variants in (held.VARIANTS, held.SMALL):
            self.assertEqual(len(set(held.plan(variants))), 80)

    def test_tampered_header_and_missing_file(self):
        for directory in ("profiles", "raw"):
            shutil.copytree(ROOT / directory, self.root / directory)
        plan = list(archive.batches(any((self.root / "raw").glob("small-*"))))
        path = self.root / "raw" / "held-small.jsonl.gz"
        raw = bytearray(path.read_bytes())
        raw[4] = 1
        path.write_bytes(raw)
        with self.assertRaisesRegex(ValueError, "gzip header"):
            archive.manifest(self.root, plan)
        path.unlink()
        with self.assertRaisesRegex(ValueError, "missing"):
            archive.manifest(self.root, plan)

    def test_held_counters_and_plans(self):
        src = ROOT / "raw" / "held-small.jsonl.gz"
        with self.assertRaisesRegex(ValueError, "incomplete sequence"):
            held.summarize(src)
        path = self.root / "held.jsonl"
        lines = gzip.decompress(src.read_bytes()).decode().splitlines()
        for key, value, reason in [("procs", 8, "invalid reading"), ("heap_alloc", -1, "invalid reading"),
                                   ("total_alloc", 0, "cumulative"), ("goroutines", 90, "concurrency")]:
            with self.subTest(key=key):
                row = json.loads(lines[0])
                row["rows"][1][key] = value
                path.write_text("\n".join([json.dumps(row), *lines[1:]]))
                with self.assertRaisesRegex(ValueError, reason):
                    held.summarize(path, held.SMALL)

    def test_child_environment(self):
        with patch.dict(os.environ, {"SUB2API_OVERRIDE": "test", "AUDIT_N": "1", "SOAK_N": "1",
                                     "HELD_COUNT": "1", "TOSUB2_TEST": "1", "PATH": "kept"}, clear=True):
            self.assertEqual(isolated_env(), {"PATH": "kept"})

    def test_followup_mirrored_batches(self):
        # Synthetic inputs exercise the optional plan without launching the driver.
        for batch in list(archive.batches(True))[-3:]:
            src = self.root / batch.name
            src.mkdir()
            conf = SimpleNamespace(source=src, blocks=2, **batch._asdict())
            for turn in range(1, 5):
                for pos, tag in enumerate(batch.variants[::1 if turn % 2 else -1], 1):
                    write_trial(conf, turn, pos, tag)
            for path in src.iterdir():
                rows = [json.loads(line) for line in path.read_text().splitlines()]
                rows[2]["ns"]["five_reads"] = [10] * batch.cycles
                rows[2]["elapsed_ns"] = 100000
                rows.insert(3, dict(rows[2], block=2))
                path.write_text("".join(json.dumps(row) + "\n" for row in rows))
            target = self.root / ("report-" + batch.name)
            result = batch.report(src, target, soak)
            self.assertEqual(list(result), archive.SMALL)
            self.assertEqual(result["s24+sum+page"]["p95_us"], result["base"]["p95_us"])


if __name__ == "__main__":
    unittest.main()
