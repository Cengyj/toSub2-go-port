#!/usr/bin/env python3
"""Compare two JSONL files from io_counts.py, with paired workload checks."""
import argparse, json
from pathlib import Path

def read(path, variant):
    result={}
    for line in path.read_text().splitlines():
        row=json.loads(line)
        if "stages" in row or row.get("mode")=="durable-stage-timing":
            raise SystemExit("This is a durable stage timing result. Use io_stage_report.py instead.")
        if row.get("counter_schema")!=2:
            raise SystemExit("Re-run the call-count overlay for both source versions with counter_schema 2.")
        key=(row["case"],row["size"])
        if row["variant"]!=variant or key in result: raise ValueError("wrong side or repeated workload")
        result[key]=row
    if not result: raise ValueError("empty result")
    return result

def main():
    p=argparse.ArgumentParser()
    p.add_argument("before",type=Path)
    p.add_argument("after",type=Path)
    p.add_argument("--fields",default="content_reads,read_bytes,file_writes,write_bytes,file_sync,dir_sync,lstat,fstat,unix_dir_open,openat,bulk_calls,bulk_entries")
    p.add_argument("--group",help="for example runs or items, default all groups")
    a=p.parse_args()
    old,new=read(a.before,"before"),read(a.after,"after")
    if old.keys()!=new.keys(): raise ValueError("mismatched workload sets")
    fields=a.fields.split(",")
    known=set("content_reads file_read_calls read_bytes eof file_writes write_bytes file_sync dir_sync renames durable_removals open open_file unix_dir_open unix_dir_open_errors openat openat_errors lstat stat fstat post_read_fstat entry_info directory_lists directory_names bulk_calls bulk_entries bulk_errors bulk_record_bytes status_versions status_version_misses".split())
    known.update(k+"_errors" for k in ("file_sync","dir_sync","renames","durable_removals"))
    detail=set(("directory_open directory_close relative_close pre_read_fstat "
                "permission_checks permission_errors raw_fstat raw_fstat_eintr "
                "raw_read raw_read_eintr raw_read_bytes temp_cleanup_attempts "
                "temp_cleanup_missing temp_cleanup_errors").split())
    detail.update(k+"_errors" for k in ("directory_open","directory_close","relative_close","raw_fstat","raw_read"))
    if detail.intersection(fields) and any(r.get("counter_detail") not in (1,2) for r in [*old.values(),*new.values()]):
        raise SystemExit("Detailed counters require both files to be collected with counter_detail 1 or 2.")
    known.update(detail)
    lookups={"lstat_version","raw_lstat","raw_lstat_eintr","raw_lstat_errors"}
    if lookups.intersection(fields) and any(r.get("counter_detail")!=2 for r in [*old.values(),*new.values()]):
        raise SystemExit("LstatVersion counters require both files to be collected with counter_detail 2.")
    known.update(lookups)
    if not a.group:
        known.add("body_bytes")  # entire HTTP response, never a storage bucket
    if set(fields)-known:
        raise ValueError("unrecognized metric "+str(set(fields)-known))
    if a.group and all(a.group not in r["by_group"] for r in [*old.values(),*new.values()]):
        raise ValueError("unknown path group")
    if a.group in {"control_other", "observation"} and set(fields).intersection({
        "file_writes", "write_bytes", "file_sync", "renames", "dir_sync", "temp_cleanup_attempts"
    }):
        print("按调用当时的路径分组。观察文件的临时写入与同步计入 `control_other`，替换计入 `observation`。"
              "这些数据无法单独还原观察文件的写入字节。\n")
    print("| 场景 | 条目数 | 样本 | "+" | ".join("`"+key+"`" for key in fields)+" |")
    print("|---|"+"---:|"*(2+len(fields)))
    for key,x in old.items():
        y=new[key]
        if any(x[f]!=y[f] for f in ("test","samples","platform","procs")):
            raise ValueError("mismatched conditions "+str(key))
        left,right=(r["by_group"].get(a.group,{}) if a.group else r["total"] for r in (x,y))
        def metric(k):
            start,end=(x[k],y[k]) if k=="body_bytes" else (left.get(k,0),right.get(k,0))
            return format(start,",") if start==end else f"{start:,} → {end:,}"
        print(f"| `{key[0]}` | {key[1]:,} | {x['samples']} | "+" | ".join(metric(k) for k in fields)+" |")

if __name__=="__main__": main()
