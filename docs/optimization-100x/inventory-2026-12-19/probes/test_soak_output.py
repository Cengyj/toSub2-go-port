from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

import soak


class CaptureTests(unittest.TestCase):
    def setUp(self):
        tmp = TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.final = Path(tmp.name) / "sample.jsonl"
        self.partial = self.final.with_name("sample.jsonl.partial")

    def test_publish_on_success(self):
        with soak.capture(self.final) as out:
            out.write("complete")
            self.assertFalse(self.final.exists())
        self.assertEqual(self.final.read_text(), "complete")
        self.assertFalse(self.partial.exists())

    def test_interruption_keeps_only_the_partial_capture(self):
        with self.assertRaises(InterruptedError):
            with soak.capture(self.final) as out:
                out.write("incomplete")
                raise InterruptedError()
        with self.assertRaises(FileExistsError):
            with soak.capture(self.final):
                self.fail("existing partial opened")
        self.assertEqual(self.partial.read_text(), "incomplete")
        self.assertFalse(self.final.exists())

    def test_no_overwrite_even_if_name_taken_after_preflight(self):
        with self.assertRaises(FileExistsError):
            with soak.capture(self.final) as out:
                self.final.write_text("prior")
                out.write("late")
        self.assertEqual(self.final.read_text(), "prior")
        self.assertEqual(self.partial.read_text(), "late")

    def test_refuse_existing_or_dangling_outputs(self):
        other = self.final.with_name("absent")
        for path in (self.final, self.partial):
            for link in (False, True):
                if link:
                    path.symlink_to(other)
                else:
                    path.write_text("prior")
                with self.assertRaises(FileExistsError):
                    with soak.capture(self.final):
                        self.fail("existing output opened")
                self.assertFalse(other.exists())
                if link:
                    self.assertTrue(path.is_symlink())
                else:
                    self.assertEqual(path.read_text(), "prior")
                path.unlink()
                self.assertFalse(self.partial.exists())


if __name__ == "__main__":
    unittest.main()
