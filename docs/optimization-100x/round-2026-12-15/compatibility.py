#!/usr/bin/env python3
"""Alternate the two real v2 readers and writers against one synthetic copy."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

TEST = r'''
package jobs
import (
    "encoding/json"
    "fmt"
    "os"
    "testing"
    "time"

    "tosub2-go-port/internal/credentials"
    "tosub2-go-port/internal/store"
)

func TestLocalV2Interchange(t *testing.T) {
    st,err:=store.New(TEST_ROOT)
    if err!=nil { t.Fatal(err) }
    m:=NewManager(t.Context(),1,st,nil)
    m.SetCredentialStore(credentials.NewMemoryStore())
    defer m.cancel()
    if err:=m.Restore(t.Context());err!=nil { t.Fatal(err) }
    if len(m.List())!=2 || len(m.ListTrash())!=1 || len(m.pending)!=0 || len(m.active)!=0 {
        t.Fatal("incorrect recovery cardinality or scheduling")
    }
    first,ok:=m.Get("published")
    if !ok || len(first.Logs)!=2 || first.Logs[1]!="synthetic second line" || first.ManualExpiresAt!=fmt.Sprintf("%d-01-01T00:00:00Z",YEAR) {
        t.Fatal("lost active record, previous update or history")
    }
    other,ok:=m.Get("interrupted")
    if !ok || other.Status!=StatusFailed || other.OperationStatus!="interrupted" {
        t.Fatal("interrupted action lost or resumed")
    }
    retained,ok:=m.GetTrash("retained")
    if !ok || len(retained.Jobs)!=1 || retained.State!=TrashStateTrashed || len(retained.Jobs[0].Logs)!=1 || retained.Jobs[0].Logs[0]!="synthetic retained line" {
        t.Fatal("lost trash")
    }
    next:=time.Date(YEAR+1,1,1,0,0,0,0,time.UTC)
    if _,err=m.SetManualExpiryContext(t.Context(),first.ID,&next);err!=nil { t.Fatal(err) }
    if err:=m.Shutdown(t.Context());err!=nil { t.Fatal(err) }
    raw,err:=os.ReadFile(st.Path("job-meta.json"))
    var doc struct{
        Version int
        Jobs []json.RawMessage
        Trash []json.RawMessage
    }
    if err!=nil || json.Unmarshal(raw,&doc)!=nil || doc.Version!=2 || len(doc.Jobs)!=2 || len(doc.Trash)!=1 || raw[len(raw)-1]!='\n' {
        t.Fatal("invalid on-disk contract")
    }
    t.Logf("verified year=%d,next=%d,jobs=2,trash=1,pending=0,active=0,version=2",YEAR,YEAR+1)
}
'''


def main(old, new):
    with tempfile.TemporaryDirectory(prefix="synthetic-v2-") as scratch:
        temp = Path(scratch)
        root = temp / "state"
        root.mkdir(mode=0o700)
        data = {
            "version": 2,
            "jobs": [
                {"id": "published", "email": "one@example.test", "status": "imported",
                 "manual_expires_at": "2030-01-01T00:00:00Z",
                 "logs": ["synthetic first line", "synthetic second line"]},
                {"id": "interrupted", "email": "two@example.test", "status": "queued"},
            ],
            "trash": [{"id": "retained", "email": "three@example.test", "state": "trashed",
                       "deletedAt": "2026-12-01T00:00:00Z",
                       "jobs": [{"id": "removed", "email": "three@example.test",
                                 "status": "imported", "logs": ["synthetic retained line"]}]}],
        }
        metadata = root / "job-meta.json"
        metadata.write_text(json.dumps(data) + "\n")
        metadata.chmod(0o600)
        for i, tree in enumerate([old, new, old, new]):
            fixture = temp / "synthetic_v2_test.go"
            fixture.write_text(TEST.replace("TEST_ROOT", json.dumps(str(root))).replace("YEAR", str(2030 + i)))
            overlay = temp / "overlay.json"
            overlay.write_text(json.dumps({"Replace": {
                str(tree / "internal/jobs" / fixture.name): str(fixture)}}))
            result = subprocess.check_output(
                ["go", "test", "-v", "-count=1", "-buildvcs=false", "-overlay=" + str(overlay),
                 "-run", "^TestLocalV2Interchange$", "./internal/jobs"],
                cwd=tree, env=dict(os.environ, PWD=str(tree), GOPROXY="off", GOTELEMETRY="off"),
                text=True)
            row, = [line.split("verified ")[1] for line in result.splitlines() if "verified year=" in line]
            assert "\nPASS\n" in result, "missing successful test"
            print("old" if tree == old else "new", row, flush=True)
        saved = json.loads(metadata.read_text())
        assert saved["version"] == 2
        assert next(r for r in saved["jobs"] if r["id"] == "published")["manual_expires_at"] == "2034-01-01T00:00:00Z"
        print("four round trips and final file verified")


if __name__ == "__main__":
    if len(sys.argv) != 2 or Path(sys.argv[1]).resolve() == Path.cwd():
        raise SystemExit("usage: compatibility.py ORIGINAL_SOURCE_DIRECTORY")
    main(Path(sys.argv[1]).resolve(), Path.cwd())
