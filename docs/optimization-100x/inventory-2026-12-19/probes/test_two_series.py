"""Small synthetic intersections. No raw process, Go program or network."""
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from report import PLAN, csv_file
import two_series as cross


def fixture(root, first):
    perf,res=root/"perf",root/"res"
    perf.mkdir(parents=True)
    res.mkdir()
    stage="formal19" if first else "delivery47"
    rows=[]
    for metric in ["p95_ms","p99_ms","ops_s" if first else "alloc_B"]:
        latency=metric.startswith("p")
        rows.append(dict(group="beyond",case="http.workflow",size=200000,metric=metric,
                         before=10,after=9 if metric=="ops_s" else 11,reason="over_5pct",loss_pct=10,
                         cost_unit="ms" if latency else "loop_ms/op" if first else "B/op",cost_delta=1,
                         samples_per_side=6,rounds=2,samples_per_round=3,
                         worse_rounds=1 if metric=="p99_ms" and first else 2,
                         over_5pct_rounds=1 if metric=="p99_ms" else 2,
                         pooled_rank_is_max=latency or None,round_rank_is_max=latency or None))
    csv_file(perf/"regressions.csv",rows)
    count=dict.fromkeys(cross.reg.FIELDS,0)
    count.update({r["metric"]:1 for r in rows})
    csv_file(perf/"retest.csv",[dict(group="beyond",size=200000,checked=7,paired=1,incomplete=0,
              unpaired=0,capacity_only=0,over_5pct=3,from_zero=0,all_rounds_worse=2 if first else 3,
              pooled_max_rank=2,**count)])
    status="from_zero" if first else "over_5pct"
    resources=[dict(group="beyond",case="http.workflow",size=200000,metric="disk_read_B",
                    id=stage+":beyond:http.workflow:200000:disk_read_B",unit="B/op",status=status,
                    samples=6,rounds=2,measured_pairs=2,worse_pairs=2,over_5pct_pairs=0 if first else 1,
                    before=0 if first else 16,after=32,change=32 if first else 16,loss_pct="" if first else 100)]
    for name in ("resources","resource-flags"):
        csv_file(res/(name+".csv"),resources)
    info=dict(series=stage,subset=False,raw_sha256=("a" if first else "b")*64,rows=1,flags=1,statuses={status:1})
    (root/"raw.jsonl.sha256").write_text(info["raw_sha256"]+"  raw.jsonl\n")
    (root/"coverage.csv").write_text(stage+"\n")
    (res/"resource-skips.csv").write_text("id,reason\n")
    cross.reg.write_identity(root,perf)
    info["coverage_sha256"] = cross.csv_digests(root,["coverage.csv"])["coverage.csv"]
    info["csv_sha256"] = cross.csv_digests(res,["resources.csv","resource-flags.csv","resource-skips.csv"])
    (res/"resource-summary.json").write_text(json.dumps(info))
    return perf,res


class TestIntersection(unittest.TestCase):
    def setUp(self):
        tmp=tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root=Path(tmp.name)
        self.inputs=(*fixture(root/"a",True),*fixture(root/"b",False))
        self.out=root/"out"
        patcher=patch.object(cross,"PLAN",{k:m for k,m in PLAN.items() if m[0]=="beyond"})
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_scope_counts_and_mixed_baseline(self):
        cross.build(*self.inputs,self.out)
        text=(self.out/"README.md").read_text()
        self.assertIn("| 性能 | 3 | 3 | 2 | 2 | 0 | 1 | 1 |",text)
        self.assertIn("| 资源 | 1 | 1 | 1 | 0 | 1 | 1 | 0 |",text)
        self.assertIn("第 47 版",text)
        self.assertNotIn("第 45 版",text)
        rows={r["指标"]:r for r in cross.reg.read(self.out/"common.csv")}
        self.assertEqual(set(rows),{"p95_ms","p99_ms","disk_read_B"})
        self.assertEqual(rows["p95_ms"]["首轮合并分位取最大值"],"True")
        self.assertEqual(rows["p99_ms"]["两轮每对均较差"],"False")
        r=rows["disk_read_B"]
        self.assertEqual((r["首轮损失百分比"],r["交付轮损失百分比"]),("","100"))
        self.assertEqual((r["首轮绝对代价"],r["交付轮绝对代价"]),("32","16"))
        self.assertEqual(r["两轮每对均超过5%"],"False")

    def test_swapped_or_reused_performance_folders(self):
        a,b,c,d=self.inputs
        for left,right in [(c,a),(a,a),(c,c)]:
            with self.subTest(left=left,right=right),self.assertRaisesRegex(ValueError,"different performance"):
                cross.build(left,b,right,d,self.out)
        (a.parent/"coverage.csv").write_text("other run\n")
        cross.reg.write_identity(a.parent,a)
        with self.assertRaisesRegex(ValueError,"different performance"):
            cross.build(*self.inputs,self.out)
        self.assertFalse(self.out.exists())

    def test_invalid_sources_and_same_round(self):
        a,b,c,d=self.inputs
        with self.assertRaises(ValueError):
            cross.build(c,d,a,b,self.out)
        for folder,file,old,new in [(a,"regressions.csv","True","False"),
             (b,"resource-flags.csv","from_zero","within_limit"),
             (b,"resource-summary.json","false","true"),
             (b,"resource-summary.json","a"*64,"b"*64),
             (d,"resources.csv","delivery47","formal19")]:
            path=folder/file
            content=path.read_bytes()
            self.assertIn(old.encode(),content)
            path.write_bytes(content.replace(old.encode(),new.encode()))
            with self.subTest(file=file),self.assertRaises(ValueError):
                cross.build(*self.inputs,self.out)
            path.write_bytes(content)
        self.assertFalse(self.out.exists())


if __name__=="__main__":
    unittest.main()
