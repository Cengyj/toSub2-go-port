from pathlib import Path
import json, os, subprocess, tempfile

audit_dir = Path(__file__).resolve().parent
project_dir = audit_dir.parents[2]
with tempfile.TemporaryDirectory(prefix="tosub2-plan-audit-") as temp_dir:
    overlay = Path(temp_dir) / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {
        str(project_dir / "internal/inventory/plan_rotation_audit_test.go"):
        str(audit_dir / "plan_rotation_audit_test.go.txt")
    }}))
    env = dict(os.environ, GOMAXPROCS="2")
    result = subprocess.run(["go", "test", "-overlay", str(overlay), "-run",
        "^TestAuditPlanRotationProjectionTracksCurrentMaterial$", "-count=1", "-v", "-p=1",
        "./internal/inventory"], cwd=project_dir, env=env)
    raise SystemExit(result.returncode)
