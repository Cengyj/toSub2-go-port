#!/usr/bin/env python3
"""Local, synthetic inventory readback checks at two write boundaries."""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent
INVENTORY = "TestAuditBatchVersionAfterRecovery"
MAINTENANCE = "TestAuditMaintenanceInventoryReadback"
BINDING = "TestRefreshRecoveryRejectsChangedSourceOrBinding"
TESTS = {
    "internal/inventory": [INVENTORY, "TestInventoryBackupRestoreAcrossInterruptedDispatch"],
    "internal/console": [MAINTENANCE],
    "internal/credentials": [
        "TestStateKeychainNamespaceAndSecretArgumentIsolation",
        "TestStateKeychainSurvivesCredentialDeletionAndBindsIdentity",
        "TestIsolatedKeychainServiceAndRootFreezeAtConstruction",
    ],
    "cmd/tosub2": [BINDING],
}
PHASES = ("item-commit", "batch-commit")
BINDINGS = ("source-content", "source-path", "target-path", "email", "auth-origin",
            "client", "recovery-version", "source-version", "hash", "target-content")
REPORT = re.compile(r"(reopen|after-confirm|after-conflicts|after-exact-replay) "
                    r"GET=(partial|complete) disk=(partial|pending|complete) "
                    r"schema=([12]) protected_generations=2$")


def validate(lines):
    passes, records, packages = set(), {}, set()
    for event in map(json.loads, lines):
        package = event.get("Package", "").removeprefix("tosub2-go-port/")
        action = event["Action"]
        if action in ("skip", "fail", "build-fail"):
            raise ValueError("failed or skipped test")
        name = event.get("Test")
        if action == "pass":
            if name is None:
                packages.add(package)
            else:
                key = (package, name)
                if key in passes:
                    raise ValueError("duplicate test")
                passes.add(key)
        if action == "output" and name and name.startswith(INVENTORY + "/"):
            match = REPORT.search(event.get("Output", "").strip())
            if match:
                phase = name.split("/", 1)[1]
                key = (phase, match[1])
                if package != "internal/inventory" or key in records or phase not in PHASES:
                    raise ValueError("duplicate or unexpected report")
                records[key] = match.group()
    expected = {(package, name) for package in TESTS for name in TESTS[package]}
    expected.update(("internal/inventory", INVENTORY + "/" + phase) for phase in PHASES)
    expected.update(("cmd/tosub2", BINDING + "/" + item) for item in BINDINGS)
    if not expected.issubset(passes) or {p for p in passes if "/" not in p[1]} != {
            p for p in expected if "/" not in p[1]} or packages != set(TESTS):
        raise ValueError("missing or unexpected tests")
    detail = []
    for phase in PHASES:
        for step in ("reopen", "after-confirm", "after-conflicts", "after-exact-replay"):
            get = "partial" if phase == "item-commit" and step == "reopen" else "complete"
            disk = "partial" if phase == "item-commit" else "pending"
            settled = step == "after-exact-replay"
            line = (f"{step} GET={get} disk={'complete' if settled else disk} "
                    f"schema={1 if settled else 2} protected_generations=2")
            if records.get((phase, step)) != line:
                raise ValueError("mismatched readback")
            detail.append(f"{phase} {line}")
    # Output only the fixed allowlist of test names and status fields.
    return [f"PASS {pkg} {name}" for pkg, name in sorted(expected)] + detail


def verify(root):
    with tempfile.TemporaryDirectory(prefix="maintenance-check-") as tmp:
        work = Path(tmp).resolve()
        overlay = {}
        for pkg, name in [("inventory", "batch_version"), ("console", "maintenance")]:
            target = root / "internal" / pkg / ("zz_audit_" + name + "_test.go")
            if target.exists() or target.is_symlink():
                raise ValueError("overlay path in use")
            overlay[str(target)] = str(HERE / (name + ".gotxt"))
        spec = work / "overlay.json"
        spec.write_text(json.dumps({"Replace": overlay}))
        env = {k: v for k, v in os.environ.items() if k in {
            "PATH", "HOME", "GOPATH", "GOMODCACHE", "GOCACHE", "GOTOOLCHAIN",
            "SDKROOT", "SYSTEMROOT", "DEVELOPER_DIR", "LANG", "LC_ALL"}}
        env.update(GOPROXY="off", GOWORK="off", GOFLAGS="-p=1", GOMAXPROCS="3", TZ="UTC")
        for key in ("GOPATH", "GOMODCACHE", "GOCACHE"):
            env[key] = subprocess.check_output(["go", "env", key], cwd=root, env=env, text=True).strip()
        env.update(HOME=str(work), XDG_CACHE_HOME=str(work / "cache"), TMPDIR=str(work) + "/")
        regex = "^(" + "|".join(n for group in TESTS.values() for n in group) + ")$"
        result = subprocess.run(["go", "test", "-mod=readonly", "-count=1", "-timeout=3m",
                                 "-race", "-json", "-overlay=" + str(spec), "-run=" + regex,
                                 *("./" + pkg for pkg in TESTS)], cwd=root, env=env,
                                stdout=subprocess.PIPE, text=True, check=False)
        if result.returncode:
            for event in map(json.loads, result.stdout.splitlines()):
                name = event.get("Test", "").split("/", 1)[0]
                if event["Action"] == "fail" and any(name in group for group in TESTS.values()):
                    print("FAIL", name)
                if event["Action"] == "output" and name in (MAINTENANCE, INVENTORY):
                    source = re.search(r"zz_audit_\w+_test.go:\d+", event.get("Output", ""))
                    if source:
                        print(name, source.group())
                if event["Action"] == "build-output":
                    print(event.get("Output", "").strip())
            raise SystemExit("isolated Go checks failed")
        return validate(result.stdout.splitlines())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--before", type=Path, required=True)
    parser.add_argument("--after", type=Path, required=True)
    args = parser.parse_args()
    os.umask(0o077)
    if args.before.resolve() == args.after.resolve():
        parser.error("specify two different snapshots")
    for side in ("before", "after"):
        print(side, flush=True)
        for line in verify(getattr(args, side).resolve(strict=True)):
            print(line, flush=True)


if __name__ == "__main__":
    main()
