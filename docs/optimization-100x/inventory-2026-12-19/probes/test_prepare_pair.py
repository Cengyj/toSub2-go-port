"""Synthetic snapshot metadata and empty temporary directories only."""
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from prepare_pair import destination, manifest_digest, trial_files


def change(name, parent, files, expected):
    return dict(name=name, parent=parent, files=files, manifest_sha256=manifest_digest(expected))


def sample():
    return dict(after={"a": "2", "b": "1"}, trials=[
        change("stage47", "after", {"a": "1", "b": None}, {"a": "1"}),
        change("stage19", "stage47", {"b": "3"}, {"a": "1", "b": "3"}),
    ])


class TestOutputPath(unittest.TestCase):
    def test_output(self):
        with TemporaryDirectory() as root:
            work = Path(root).resolve()
            src = work / "Source"
            src.mkdir()
            alias, dangling = work / "alias", work / "dangling"
            alias.symlink_to(src, target_is_directory=True)
            dangling.symlink_to(work / "elsewhere", target_is_directory=True)
            unsafe = [src, work, src / "subdir" / "pair", alias / "pair", dangling]
            case_alias = work / "source"
            if case_alias.exists() and case_alias.samefile(src):
                unsafe.append(case_alias / "pair")
            for path in unsafe:
                with self.subTest(path=path), self.assertRaises(ValueError):
                    destination(src, path)
            self.assertFalse((work / "elsewhere").exists())
            self.assertEqual(destination(src, work / "new" / "pair"), work / "new" / "pair")


class TestSnapshotMetadata(unittest.TestCase):
    def test_chain(self):
        manifest = sample()
        versions = trial_files(manifest)
        self.assertEqual(manifest, sample())
        self.assertEqual(versions["stage47"], {"a": "1"})
        self.assertEqual(versions["stage19"], {"a": "1", "b": "3"})

    def test_wrong_layer(self):
        manifest = sample()
        manifest["trials"][0]["files"]["a"] = "wrong"
        with self.assertRaises(ValueError):
            trial_files(manifest)

    def test_unexpected_keys(self):
        for update in (dict(name="stage47"), dict(name="../outside"), dict(parent="missing")):
            manifest = sample()
            manifest["trials"][1].update(update)
            with self.assertRaises(ValueError):
                trial_files(manifest)


if __name__ == "__main__":
    unittest.main()
