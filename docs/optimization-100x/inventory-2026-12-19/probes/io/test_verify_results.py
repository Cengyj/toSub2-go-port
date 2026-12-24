"""Offline checks for counts and diagnostics. Alter only disposable copies."""
from contextlib import redirect_stdout
import io
import json
from pathlib import Path
import shutil
import tempfile
import unittest

from io_report import read
from verify_results import (check_conditional, check_files, check_row, check_stages,
                            raw_names, read_fallback, verify)

ROOT = Path(__file__).resolve().parents[2] / "evidence" / "io"


class EvidenceTests(unittest.TestCase):
    def test_recompute_all_tables(self):
        with tempfile.TemporaryDirectory() as temp, redirect_stdout(io.StringIO()):
            out = Path(temp) / "tables"
            verify(ROOT, out)
            self.assertEqual(len(list(out.glob("*.md"))), 9)
            for report in out.iterdir():
                self.assertEqual(report.read_bytes(), (ROOT / report.name).read_bytes())

    def test_changed_file_or_table(self):
        with tempfile.TemporaryDirectory() as temp, redirect_stdout(io.StringIO()):
            work = Path(temp) / "evidence"
            shutil.copytree(ROOT, work)
            with (work / "common.md").open("ab") as output:
                output.write(b"\n")
            with self.assertRaisesRegex(ValueError, "report mismatch"):
                verify(work, None)
            with (work / "common-after.jsonl").open("ab") as output:
                output.write(b"\n")
            with self.assertRaisesRegex(ValueError, "SHA-256"):
                check_files(work)

    def test_observation_publication(self):
        row = read(ROOT / "more-after.jsonl", "after")[("policy.observe", 1000)]
        check_row(row)
        observation = row["by_group"]["observation"]
        self.assertEqual(observation["renames"], 1)
        self.assertEqual(observation.get("file_writes", 0), 0)
        observation["renames"] = 0
        with self.assertRaisesRegex(ValueError, "publication counts"):
            check_row(row)

    def test_handle_and_group_totals(self):
        row = read(ROOT / "common-after.jsonl", "after")[("read.cold", 1000)]
        row["total"]["read_bytes"] += 1
        with self.assertRaisesRegex(ValueError, "group sum"):
            check_row(row)
        row["by_group"]["items"]["relative_close"] -= 1
        with self.assertRaisesRegex(ValueError, "relative open"):
            check_row(row)

    def test_conditional_read_needs_evidence(self):
        rows = read(ROOT / "poll-after.jsonl", "after")
        rows[("poll.stable", 10000)]["by_group"]["observation"]["status_versions"] -= 1
        with self.assertRaisesRegex(ValueError, "unverified observation"):
            check_conditional(rows, "after", "poll", 10000)

    def test_lifecycle_traffic_is_not_additional_body_bytes(self):
        row = read(ROOT / "more-after.jsonl", "after")[("life.manual", 3)]
        row["body_bytes"] += row["http_traffic"]["response_bytes"]
        with self.assertRaisesRegex(ValueError, "traffic mismatch"):
            check_row(row)

    def test_named_round_trip(self):
        sections = ("poll", "stages", "fallback")
        with tempfile.TemporaryDirectory() as temp, redirect_stdout(io.StringIO()):
            work, save, out = (Path(temp) / name for name in ("work", "save", "out"))
            work.mkdir()
            reports = {"poll.md", "stages-before.md", "stages-after.md"}
            raw = set(raw_names(sections))
            for name in raw | reports:
                shutil.copy2(ROOT / name, work / name)
            with self.assertRaises(FileNotFoundError):
                verify(work, sections=sections)
            verify(work, sections=sections, archive=save)
            reports.add("fallback.md")
            self.assertEqual({p.name for p in save.iterdir()}, raw | reports | {"SHA256SUMS"})
            for name in raw | reports:
                self.assertEqual((save / name).read_bytes(), (ROOT / name).read_bytes())
            verify(save, out, sections)
            self.assertEqual({p.name for p in out.iterdir()}, reports)
            with self.assertRaises(FileExistsError):
                verify(save, out, ("fallback",))
            with self.assertRaises(FileNotFoundError):
                verify(save)  # the subset cannot stand in for the full archive

    def test_unknown_duplicate_or_empty_selection(self):
        for sections in [(), ("",), ("poll", "poll"), ("../poll",), ("stage",)]:
            with self.subTest(sections=sections), self.assertRaisesRegex(ValueError, "section"):
                check_files(ROOT, sections)

    def test_invalid_stage_inputs(self):
        path = ROOT / "stages-after.jsonl"
        with self.assertRaisesRegex(ValueError, "unexpected stage input"):
            check_stages(path, "before")
        with self.assertRaisesRegex(SystemExit, "durable stage"):
            read(path, "after")
        for key, field, number, reason in [
                ("file_sync", "calls", 61, "wrong commit"),
                ("ensure_parent", "errors", 1, "invalid stage"),
                ("directory_sync_only", "ns", 10**18, "exceeds enclosing"),
                ("ancestor.01", "calls", 63, "ancestor count"),
                ("write", "ns", -1, "invalid stage")]:
            with self.subTest(key=key), tempfile.TemporaryDirectory() as temp:
                changed = Path(temp) / path.name
                rows = [json.loads(line) for line in path.read_text().splitlines()]
                rows[0]["stages"][key][field] = number
                changed.write_text("".join(json.dumps(r) + "\n" for r in rows))
                with self.assertRaisesRegex(ValueError, reason):
                    check_stages(changed, "after")

    def test_fallback_rejects_incomplete_and_unsafe_evidence(self):
        path = ROOT / "fallback-after.txt"
        with self.assertRaisesRegex(ValueError, "unexpected hint read"):
            read_fallback(path, "before")
        for case, old, new, reason in [
                ("exact", "runs reads=1", "runs reads=0", "journal read"),
                ("corrupt", "sync=1", "sync=0", "directory sync"),
                ("wrong-mode", "last reads=0", "last reads=1", "hint read"),
                ("missing", "open=0", "open=1", "verification mismatch"),
                ("unreadable-journal", "runs reads=0", "runs reads=1", "journal read"),
                ("directory-fallback", "dirList=1", "dirList=0", "enumeration")]:
            with self.subTest(case=case), tempfile.TemporaryDirectory() as temp:
                changed = Path(temp) / path.name
                lines = path.read_text().splitlines()
                i = lines.index("=== RUN   TestAuditFallback/" + case) + 1
                self.assertIn(old, lines[i])
                lines[i] = lines[i].replace(old, new)
                changed.write_text("\n".join(lines) + "\n")
                with self.assertRaisesRegex(ValueError, reason):
                    read_fallback(changed, "after")
        with tempfile.TemporaryDirectory() as temp:
            changed = Path(temp) / path.name
            changed.write_text(path.read_text().replace("PASS: TestAuditFallback/exact", "SKIP: TestAuditFallback/exact"))
            with self.assertRaisesRegex(ValueError, "missing fallback PASS"):
                read_fallback(changed, "after")
            changed.write_text("\n".join(path.read_text().splitlines()[:-1]))
            with self.assertRaisesRegex(ValueError, "incomplete fallback"):
                read_fallback(changed, "after")

    def test_corrupt_diagnostic_report_or_log(self):
        with tempfile.TemporaryDirectory() as temp, redirect_stdout(io.StringIO()):
            work = Path(temp) / "work"
            out = Path(temp) / "out"
            shutil.copytree(ROOT, work)
            for group, name in [("stages", "stages-after.md"), ("fallback", "fallback.md")]:
                with (work / name).open("ab") as output:
                    output.write(b"\n")
                with self.assertRaisesRegex(ValueError, "report mismatch"):
                    verify(work, out, (group,))
                self.assertFalse(out.exists())
            with (work / "fallback-before.txt").open("ab") as output:
                output.write(b"\n")
            with self.assertRaisesRegex(ValueError, "SHA-256"):
                check_files(work, ("fallback",))


if __name__ == "__main__":
    unittest.main()
