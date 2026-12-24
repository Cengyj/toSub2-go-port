#!/usr/bin/env python3
"""从源码证据复算文件和行数差异。仅调用 Git 的统计模式，不应用补丁。"""
import argparse
from collections import Counter, defaultdict
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import zlib

GUIDES = {
    "docs/credential-inventory.md", "docs/credential-inventory-validation.md",
    "docs/inventory-storage.md", "docs/inventory-protocol.md",
}
FRONT = {"web/src": "业务", "web/test": "测试", "web/dist": "构建产物", "cmd/tosub2/web/dist": "构建产物"}
HEX = re.compile(r"[0-9a-f]{64}")


def unique_object(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError("清单含重复字段或路径")
    return result


def check_path(name):
    if (not isinstance(name, str) or any(c in name for c in ("\0", "\\", ":"))
            or any(piece.lower() in ("", ".", "..", ".git") for piece in name.split("/"))):
        raise ValueError("清单中存在非规范相对路径")


def category(name):
    check_path(name)
    if name in GUIDES:
        return "指南", "文档"
    for prefix, role in FRONT.items():
        if name.startswith(prefix + "/"):
            return prefix, role
    package, _, leaf = name.rpartition("/")
    if re.fullmatch(r"(?:internal|cmd)(?:/[A-Za-z0-9_.-]+)+", package) and leaf.endswith(".go"):
        test = leaf.endswith("_test.go") or package == "internal/testsupport" or "testdata" in package.split("/")
        return package, "测试" if test else "业务"
    raise ValueError(f"未分类的变更路径 {name!r}")


def read_bundle(bundle):
    info = json.loads((bundle / "source.json").read_text(encoding="utf-8"), object_pairs_hook=unique_object)
    for side in ("before", "after"):
        files = info[side]
        if not isinstance(files, dict):
            raise ValueError(f"{side} 应为路径到 SHA-256 的映射")
        for name, digest in files.items():
            check_path(name)
            if not isinstance(digest, str) or not HEX.fullmatch(digest):
                raise ValueError(f"{side} 存在无效的文件摘要")
        raw = json.dumps(files, sort_keys=True, ensure_ascii=False, indent=1).encode("utf-8")
        if hashlib.sha256(raw).hexdigest() != info[side + "_manifest_sha256"]:
            raise ValueError(f"{side} 清单 SHA-256 不符")
    before, after = info["before"], info["after"]
    changed = sorted(k for k in before.keys() | after.keys() if before.get(k) != after.get(k))
    if changed != info["changed"]:
        raise ValueError("变更表与前后清单不符")
    categories = {name: category(name) for name in changed}
    patch = gzip.decompress((bundle / "changes.patch.gz").read_bytes())
    if hashlib.sha256(patch).hexdigest() != info["patch_sha256"]:
        raise ValueError("未压缩补丁 SHA-256 不符")
    return before, after, categories, patch


def numstat(patch):
    if not patch:
        return {}
    with tempfile.TemporaryDirectory() as tmp:
        env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        env.update(HOME=tmp, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                   GIT_CEILING_DIRECTORIES=str(Path(tmp).resolve().parent), LC_ALL="C")
        stats = subprocess.run(["git", "apply", "--numstat", "-z", "--no-index", "-"],
                               cwd=tmp, input=patch, env=env, stdout=subprocess.PIPE, check=True).stdout
    records = stats.split(b"\0")
    if records.pop() != b"":
        raise ValueError("Git numstat 输出不完整")
    result = {}
    for record in records:
        added, deleted, path = record.split(b"\t", 2)
        name = path.decode("utf-8")
        check_path(name)
        if name in result:
            raise ValueError(f"Git numstat 路径重复 {name!r}")
        if added == deleted == b"-":
            result[name] = Counter(binary=1)
        elif added.isdigit() and deleted.isdigit():
            result[name] = Counter(added=int(added), deleted=int(deleted))
        else:
            raise ValueError("Git numstat 行数无效")
    return result


def report(bundle):
    before, after, categories, patch = read_bundle(bundle)
    counts = numstat(patch)
    if counts.keys() != categories.keys():
        raise ValueError("Git numstat 路径与变更表不符")
    groups = defaultdict(Counter)
    totals = defaultdict(Counter)
    for name, (area, role) in categories.items():
        entry = counts[name]
        if name not in before:
            if entry["deleted"]:
                raise ValueError("新增文件出现删除行")
            entry["new"] = 1
        elif name not in after:
            if entry["added"]:
                raise ValueError("删除文件出现新增行")
            entry["removed"] = 1
        else:
            entry["modified"] = 1
        groups[area, role].update(entry)
        totals[role].update(entry)
        totals["全部"].update(entry)

    lines = ["# 源码变更规模", "",
             f"开工清单有 {len(before):,} 个文件，交付清单有 {len(after):,} 个文件，共 {len(counts):,} 个路径发生变化。",
             "业务源码小计包含 Go 业务文件和 `web/src`。测试、指南和两份构建产物单列。合计只计算每个路径一次。", "",
             "| 范围 | 类别 | 新增文件 | 修改文件 | 删除文件 | 文件合计 | 新增行 | 删除行 | 净增行 | 二进制文件 |",
             "|---|---|---:|---:|---:|---:|---:|---:|---:|---:|"]

    def row(label, role, c):
        n, m, d = c["new"], c["modified"], c["removed"]
        a, b = c["added"], c["deleted"]
        lines.append(f"| {label} | {role} | {n:,} | {m:,} | {d:,} | {n+m+d:,} | "
                     f"{a:,} | {b:,} | {a-b:+,} | {c['binary']:,} |")

    for package in sorted({area for area, _ in groups if area.startswith(("internal/", "cmd/")) and area not in FRONT}):
        for role in ("业务", "测试"):
            row(f"`{package}`", role, groups[package, role])
    for area, role in FRONT.items():
        row(f"`{area}`", role, groups[area, role])
    row("指南", "文档", groups["指南", "文档"])
    row("**业务源码小计**", "业务", totals["业务"])
    row("测试小计", "测试", totals["测试"])
    row("构建产物小计", "构建产物", totals["构建产物"])
    row("**全部变更**", "合计", totals["全部"])
    lines += ["", "## 统计口径", "",
              "- 依前后清单判定新增、修改和删除。补丁关闭了重命名识别，文件改名按旧路径删除和新路径新增计。",
              "- Go 包按目录分组。`*_test.go`、`internal/testsupport` 及 `testdata` 下的 Go 文件列入测试。",
              "- 新增行与删除行取自 `git apply --numstat -z --no-index`。二进制文件只计文件数。两份 dist 各计一次，压缩后的单行可能很长。",
              "- 已校验两份清单及未压缩补丁的 SHA-256，核对变更表与补丁路径。还原源码和逐文件核验由 `prepare_pair.py` 完成。",
              "- 静态行数差异无法衡量代码复杂度、维护成本或运行性能。", ""]
    return "\n".join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bundle", type=Path, required=True, help="含 source.json 与 changes.patch.gz 的目录")
    parser.add_argument("--out", type=Path, help="输出到新 Markdown 文件，默认写入标准输出")
    args = parser.parse_args()
    try:
        data = report(args.bundle).encode("utf-8")
        if args.out:
            with args.out.open("xb") as f:
                f.write(data)
        else:
            sys.stdout.buffer.write(data)
    except (OSError, EOFError, KeyError, TypeError, ValueError, zlib.error, subprocess.CalledProcessError) as exc:
        parser.error(str(exc))


if __name__ == "__main__":
    main()
