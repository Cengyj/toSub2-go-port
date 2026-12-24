"""Only synthetic text fixtures. Run with the project probes on PYTHONPATH."""
import csv
from fractions import Fraction
import gzip
import hashlib
import json
from pathlib import Path
import tempfile
import unittest

import report
import resource_review as screen


def rows_for(group="flow", size=100):
    plan = {name:m for name,m in report.PLAN.items() if m[0]==group and m[3]==size}
    result = []
    for g,t,c,n,samples,turn,side in plan.values():
        first = (side == "before") == bool(turn%2)
        x = dict(group=g,test=t,size=n,round=turn,variant=side,procs="4",split=False,
                 binary_sha256=("b" if side=="before" else "a")*64,
                 start=100*turn+(0 if first else 1),load=[1.0,1.0,1.0])
        if group=="restore":
            x.update(kind="AUDITLIMIT",values=dict(case="jobs.restore",size=size,stage="seed",limit_bytes=256<<20))
        else:
            x.update(dict.fromkeys(report.COUNTERS,0))
            point = dict(rss=512,footprint=400,disk_read=8,disk_write=0)
            x.update(case=c,ns=[10]*samples,elapsed_ns=12*samples,body_bytes=samples if group=="flow" else 0,
                     begin=dict(point),end=dict(point),maxrss=640,gc_pause_ns=2_000_000)
        result.append(x)
    return result,plan


def publish(root,rows,plan):
    data = b"".join(json.dumps(r).encode()+b"\n" for r in rows)
    (root/"raw.jsonl.gz").write_bytes(gzip.compress(data))
    (root/"raw.jsonl.sha256").write_text(hashlib.sha256(data).hexdigest()+"  raw.jsonl\n")
    m,c,_ = report.aggregate(rows)
    for name,values in (("coverage",report.coverage(rows,plan)), ("metrics",m), ("comparison",c)):
        report.csv_file(root/(name+".csv"),values)
    report.extras(rows,root)


class Review(unittest.TestCase):
    def setUp(self):
        d = tempfile.TemporaryDirectory()
        self.addCleanup(d.cleanup)
        self.root = Path(d.name)
        self.out = self.root / "review"

    def run_review(self):
        return screen.build(self.root,self.out,True,"fixture19")

    def test_cutoff_and_zeroes(self):
        self.assertEqual(screen.outcome(0,1),"from_zero")
        self.assertEqual(screen.outcome(0,0),"both_zero")
        self.assertEqual(screen.outcome(1,0),"to_zero")
        self.assertEqual(screen.outcome(None,0),"missing_before")
        self.assertEqual(screen.outcome(0,None),"missing_after")
        self.assertEqual(screen.outcome(None,None),"missing_both")
        self.assertEqual(screen.outcome(20,21),"within_limit")
        self.assertEqual(screen.outcome(20,21+Fraction(1,10**30)),"over_5pct")

    def test_aggregates_and_per_round(self):
        rows,plan = rows_for()
        for r in rows:
            if r["variant"]=="after":
                r["gc_pause_ns"] = 2_100_000 + int(r["round"]==1)
                r["maxrss"] += 1_000 if r["round"]==1 else 0
                r["end"]["disk_read"] += 4096 if r["round"]==2 else 0
        publish(self.root,rows,plan)
        result = self.run_review()
        self.assertEqual((result["flags"],result["rows"]),(3,len(screen.UNITS)))
        with (self.out/"resource-flags.csv").open(encoding="utf-8-sig",newline="") as f:
            flags={r["metric"]:r for r in csv.DictReader(f)}
        self.assertEqual(set(flags),{"gc_pause_us","maxrss_B","disk_read_B"})
        self.assertEqual(flags["disk_read_B"]["loss_pct"],"")
        self.assertEqual(flags["disk_read_B"]["from_zero_pairs"],"1")
        self.assertEqual(flags["disk_read_B"]["after"],"40.96")
        self.assertEqual(flags["maxrss_B"]["after"],"1640")
        self.assertEqual(flags["gc_pause_us"]["over_5pct_pairs"],"1")
        self.assertEqual(flags["gc_pause_us"]["loss_pct"],"5.000005")
        with self.assertRaises(FileExistsError):
            self.run_review()

    def test_not_instrumented_vs_unavailable(self):
        rows,plan = rows_for("cold")
        rows[0]["begin"] = {}
        publish(self.root,rows,plan)
        result = self.run_review()
        self.assertEqual(result["skipped"],{"body_not_instrumented":1})
        self.assertEqual(result["statuses"]["missing_before"],4)
        self.assertEqual(result["flags"],0)

    def test_304_is_a_measured_zero(self):
        plan = {name:m for name,m in report.PLAN.items() if m[0]=="recent" and m[3]==100}
        seeds,_=rows_for()
        rows=[]
        for m in plan.values():
            g,t,_,n,count,turn,side=m
            base=next(x for x in seeds if x["round"]==turn and x["variant"]==side)
            meta={k:base[k] for k in report.COMMON}
            meta.update(group=g,test=t)
            for case in ("recent.open","recent.stable"):
                body=0 if case=="recent.stable" and side=="after" else 100*count
                rows.append(dict(base,**meta,case=case,body_bytes=body,ns=[10]*count,elapsed_ns=12*count))
            rows.append(dict(meta,kind="AUDITHTTP",values=dict(initial=100,changed=100,observations=0,
                            requests=2*count+2,status304=count if side=="after" else 0)))
        publish(self.root,rows,plan)
        result=self.run_review()
        self.assertEqual(result["statuses"]["to_zero"],1)
        self.assertFalse(result["skipped"])
        with (self.out/"resources.csv").open(encoding="utf-8-sig",newline="") as f:
            row=next(r for r in csv.DictReader(f) if r["case"]=="recent.stable" and r["metric"]=="body_B")
        self.assertEqual((row["before"],row["after"],row["loss_pct"]),("100","0","-100"))

    def test_rejection_only(self):
        rows,plan=rows_for("restore",100000)
        publish(self.root,rows,plan)
        result=self.run_review()
        self.assertEqual(result["rows"],0)
        self.assertEqual(result["skipped"],{"capacity_receipt_only":2})

    def test_explicit_subset_and_incomplete_selection(self):
        rows,plan=rows_for()
        publish(self.root,rows[:2],dict(list(plan.items())[:2]))
        self.assertEqual(self.run_review()["skipped"],{"incomplete":1})
        with self.assertRaises(ValueError):
            screen.load(self.root,False)
        publish(self.root,rows[:-1],plan)
        with self.assertRaises(ValueError):
            screen.load(self.root,True)

    def test_untrusted_order_and_mixed_identity(self):
        for field,value in (("binary_sha256","c"*64),("start",0),("start",100)):
            with self.subTest(field=field,value=value):
                rows,plan=rows_for()
                rows[1][field]=value
                publish(self.root,rows,plan)
                with self.assertRaises(ValueError):
                    self.run_review()
                self.assertFalse(self.out.exists())

    def test_corrupt_digest_or_derived_table(self):
        rows,plan=rows_for()
        publish(self.root,rows,plan)
        (self.root/"raw.jsonl.sha256").write_text("0"*64+"  raw.jsonl\n")
        with self.assertRaises(ValueError):
            self.run_review()
        publish(self.root,rows,plan)
        path=self.root/"metrics.csv"
        with path.open(encoding="utf-8-sig",newline="") as f:
            items=list(csv.DictReader(f))
        items[0]["gc_pause_us"]="1984"
        report.csv_file(path,items)
        with self.assertRaises(ValueError):
            self.run_review()
        self.assertFalse(self.out.exists())


if __name__=="__main__":
    unittest.main()
