"""只处理临时合成证据，不使用项目快照或正式归档。"""
import gzip
import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import source_cost as cost


def sha(data):
    return hashlib.sha256(data).hexdigest()


def fixture(root, changes):
    before, after, chunks = {}, {}, []
    for name, action in changes:
        if action != "A":
            before[name] = sha(b"old\n")
        if action != "D":
            after[name] = sha(b"new\n")
        chunks.append(f"diff --git a/{name} b/{name}\n")
        if action == "A":
            chunks.append(f"new file mode 100644\n--- /dev/null\n+++ b/{name}\t\n@@ -0,0 +1 @@\n+new\n")
        elif action == "D":
            chunks.append(f"deleted file mode 100644\n--- a/{name}\t\n+++ /dev/null\n@@ -1 +0,0 @@\n-old\n")
        else:
            chunks.append(f"--- a/{name}\t\n+++ b/{name}\t\n@@ -1 +1 @@\n-old\n+new\n")
    raw = "".join(chunks).encode("utf-8")
    manifest = dict(before=before, after=after, changed=sorted(before.keys() | after.keys()), patch_sha256=sha(raw))
    for side in ("before", "after"):
        payload = json.dumps(dict(sorted(manifest[side].items())), indent=1, ensure_ascii=False).encode()
        manifest[side + "_manifest_sha256"] = sha(payload)
    (root / "source.json").write_text(json.dumps(manifest), encoding="utf-8")
    (root / "changes.patch.gz").write_bytes(gzip.compress(raw))
    return manifest, raw


class SourceCost(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

    def test_synthetic_git_patch(self):
        fixture(self.root, [("internal/a/x.go", "A"), ("internal/a/x_test.go", "M"),
                            ("web/src/旧 文件.jsx", "D"), ("web/test/y.js", "A"),
                            ("web/dist/x-old.js", "D"), ("web/dist/x-new.js", "A"),
                            ("cmd/tosub2/web/dist/index.html", "M"), ("docs/inventory-storage.md", "M")])
        text = cost.report(self.root)
        self.assertIn("**业务源码小计** | 业务 | 1 | 0 | 1 | 2 | 1 | 1 | +0 | 0 |", text)
        self.assertIn("测试小计 | 测试 | 1 | 1 | 0 | 2 | 2 | 1 | +1 | 0 |", text)
        self.assertIn("构建产物小计 | 构建产物 | 1 | 1 | 1 | 3 | 2 | 2 | +0 | 0 |", text)
        self.assertIn("**全部变更** | 合计 | 3 | 3 | 2 | 8 | 6 | 5 | +1 | 0 |", text)
        self.assertEqual(sorted(p.name for p in self.root.iterdir()), ["changes.patch.gz", "source.json"])

    def test_manifest_patch_and_file_set(self):
        data, raw = fixture(self.root, [("internal/a/x.go", "M")])
        for field, value in (("before_manifest_sha256", "0"*64), ("after_manifest_sha256", "0"*64),
                             ("patch_sha256", "0"*64), ("changed", []), ("changed", data["changed"]*2)):
            (self.root / "source.json").write_text(json.dumps({**data, field: value}))
            with self.subTest(field=field), self.assertRaises(ValueError):
                cost.report(self.root)
        altered = raw.replace(b"x.go", b"y.go")
        (self.root / "changes.patch.gz").write_bytes(gzip.compress(altered))
        (self.root / "source.json").write_text(json.dumps({**data, "patch_sha256": sha(altered)}))
        with self.assertRaisesRegex(ValueError, "路径与变更表"):
            cost.report(self.root)

    def test_command_tests_and_embedded_files_are_distinct(self):
        fixture(self.root, [("cmd/tosub2/inventory_refresh_test.go","M"),
                            ("cmd/tosub2/web/dist/index.html","M")])
        text = cost.report(self.root)
        self.assertIn("`cmd/tosub2` | 测试 | 0 | 1 | 0 | 1 |",text)
        self.assertIn("`cmd/tosub2/web/dist` | 构建产物 | 0 | 1 | 0 | 1 |",text)
        self.assertEqual(text.count("`cmd/tosub2/web/dist` |"),1)

    def test_classification_and_duplicates(self):
        for name in ("../web/src/x", "/web/test/x", "web/src/../secret", "web/.git/test",
                     "web/src//x", "web/src2/x", "docs/inventory-storage.md.tmp", "internal/a/readme"):
            with self.subTest(name=name), self.assertRaises(ValueError):
                cost.category(name)
        self.assertEqual(cost.category("internal/sub/a/x_test.go"), ("internal/sub/a", "测试"))
        self.assertEqual(cost.category("internal/testsupport/x.go")[1], "测试")
        with self.assertRaises(ValueError):
            cost.unique_object([("a", 1), ("a", 2)])

    def test_binary_and_incomplete_numstat(self):
        with patch.object(cost.subprocess, "run") as git:
            git.return_value.stdout = b"-\t-\tweb/dist/x\x00"
            self.assertEqual(cost.numstat(b"binary")["web/dist/x"]["binary"], 1)
            self.assertEqual(git.call_args.args[0], ["git", "apply", "--numstat", "-z", "--no-index", "-"])
            self.assertEqual(git.call_args.kwargs["input"], b"binary")
            for malformed in (b"1\t0\tweb/dist/x", b"1\t0\tweb/dist/x\x00"*2, b"-\t1\tweb/dist/x\x00"):
                git.return_value.stdout = malformed
                with self.assertRaises(ValueError):
                    cost.numstat(b"patch")


if __name__ == "__main__":
    unittest.main()
