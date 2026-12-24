#!/bin/bash
# Rebuild and compare the archived local results. No source build or service.
set -euo pipefail
umask 077
unset CDPATH PYTHONPATH PYTHONHOME
export PYTHONDONTWRITEBYTECODE=1 PYTHONNOUSERSITE=1 PYTHONUTF8=1
export GOWORK=off GOPROXY=off
P="$(cd "$(dirname "$0")" && pwd -P)"
D="$(cd "$P/.." && pwd -P)"
case $# in
  0) OUT=$(mktemp -d "${TMPDIR:-/tmp}/inventory-evidence.XXXXXXXX") ;;
  1) mkdir -- "$1" && OUT=$1 || exit 1 ;;
  *) echo '用法  bash verify_evidence.sh [新的复算目录]' >&2; exit 2 ;;
esac
OUT="$(cd -- "$OUT" && pwd -P)"
mkdir "$OUT/tmp" "$OUT/home"
export TMPDIR="$OUT/tmp/" HOME="$OUT/home"
printf '离线复算目录  %s\n' "$OUT"
trap 'echo "复算在第 $LINENO 行停止，已生成的文件保留在 $OUT" >&2' ERR

(cd "$P" && python3 -B -O -m unittest -v test_report.py test_regressions.py test_tables.py test_acceptance.py test_soak_summary.py test_soak_output.py test_resource_review.py test_workflow_sensitivity.py test_source_cost.py test_scale_profile.py test_two_series.py test_prepare_pair.py test_control_check.py)
(cd "$P/multi-import" && python3 -B -m unittest -v test_paired_report.py test_paired_sensitivity.py)
(cd "$P/compat" && python3 -B -m unittest -v test_restart_report.py)
python3 -B - "$D/evidence/source/source.json" <<'PYHASH'
import hashlib, pathlib, sys
if hashlib.sha256(pathlib.Path(sys.argv[1]).read_bytes()).hexdigest() != "42cf0b1880ad2af946869e2df8de0bb34fd1d5357d3236ce0e00769adff3d25b":
    raise SystemExit("Unexpected source manifest")
PYHASH
python3 -B -O "$P/source_cost.py" --bundle "$D/evidence/source" | cmp - "$D/evidence/source-cost.md"
for name in recovery-19 recovery-46; do
  python3 -B "$P/compat/restart_report.py" "$D/evidence/$name/raw.jsonl" "$OUT/$name"
  for file in summary.md metrics.csv; do cmp "$D/evidence/$name/$file" "$OUT/$name/$file"; done
done
python3 -B -O "$D/experiments/selection/expected.py" "$D/experiments/selection/samples"
# Missing processes remain missing. Do not infer a full run from a subset.
compare_reports() {
  local stored=$1 rebuilt=$2 file
  cmp "$stored/raw.jsonl.sha256" "$rebuilt/raw.jsonl.sha256"
  gzip -cd "$stored/raw.jsonl.gz" | cmp - <(gzip -cd "$rebuilt/raw.jsonl.gz")
  for file in "$rebuilt"/*.csv; do cmp "$stored/${file##*/}" "$file"; done
  for file in "$stored"/*.csv; do test -f "$rebuilt/${file##*/}"; done
}
for stage in 19 47; do
  case "$stage" in
    19) expected=eb3713ed03ff11109fe57c4d8264cc3a5f453c15be62b2791f19f3229ffbd030 ;;
    47) expected=45455ee9cf218483f52d3321fa731c22450328659017e4da8382a4603aed2992 ;;
  esac
  input="$D/round$stage"
  out="$OUT/round$stage"
  python3 -B "$P/report.py" "$input/paired/raw.jsonl.gz" "$out/paired" --partial --expect-sha256 "$expected"
  compare_reports "$input/paired" "$out/paired"
  python3 -B "$P/tables.py" "$out/paired" "$out/tables" --subset
  diff -r "$input/tables" "$out/tables"
done

# Derive the only complete, pre-specified four-size workflow from the original capture.
core="$OUT/round19/core"
python3 -B "$P/report.py" "$D/round19/paired/raw.jsonl.gz" "$core" \
  --groups flow --sizes 100,1000,10000,100000 \
  --expect-sha256 01eb377c6dc017466e836cb949242abf3ed48454beb356df878bf5bd5dd703c6
compare_reports "$D/round19/core" "$core"
python3 -B "$P/acceptance.py" "$core" --core-only | cmp - "$D/round19/acceptance.json"
python3 -B "$P/workflow_sensitivity.py" "$core/raw.jsonl.gz" | cmp - "$D/round19/workflow-sensitivity.md"
python3 -B "$P/workflow_envelope.py" "$core/raw.jsonl.gz" | cmp - "$D/round19/workflow-volume.json"

python3 -B -O "$P/io/verify_results.py" "$D/evidence/io"
for test in extended extended48; do
  soak="$D/evidence/soak/$test"
  python3 -B -O "$P/soak_summary.py" "$soak/raw.jsonl.gz" --out "$OUT/soak-$test"
  for name in summary.md soak-latency.csv soak-stages.csv; do cmp "$soak/$name" "$OUT/soak-$test/$name"; done
done
soak="$D/evidence/validation/coverage48/soak"
python3 -B -O "$P/soak_summary.py" "$soak/race.jsonl" --out "$OUT/soak-race48"
for name in summary.md soak-latency.csv soak-stages.csv; do cmp "$soak/$name" "$OUT/soak-race48/$name"; done
T="$D/experiments/maintenance-proof/paused"
(cd "$T" && python3 -B -O -m unittest -v test_measure.py)
python3 -B -O "$T/measure.py" --out "$T/candidate"
python3 -B -O "$T/measure.py" --out "$T/release"
for name in browser-http browser-http-46 browser-http-19 browser-http-17; do
  input="$D/evidence/$name"
  python3 -B "$P/browser-http/test_summary.py" "$input/raw.jsonl"
  python3 -B "$P/browser-http/visit_report.py" "$input" > "$OUT/$name.md"
  cmp "$input/summary.md" "$OUT/$name.md"
done
for stage in 46 47; do
  soak="$D/evidence/validation/stage$stage/soak"
  python3 -B "$P/soak_summary.py" "$soak/after.jsonl" "$soak/race.jsonl" --out "$OUT/new-soak-$stage"
  for name in summary.md soak-latency.csv soak-stages.csv; do cmp "$soak/$name" "$OUT/new-soak-$stage/$name"; done
done
X="$D/experiments/small-http"
(cd "$X/analysis" && python3 -B -O -m unittest -v test_report.py)
for stage in 19 48; do
  base="$X"
  if [ "$stage" = 48 ]; then base="$X/stage48"; fi
  python3 -B -O "$X/analysis/report.py" "$base/100.jsonl" "$base/1000.jsonl" --out "$OUT/small-$stage"
  diff -qr "$base/results" "$OUT/small-$stage"
done

echo '已核对两份部分矩阵、第 19 版四档主流程和所列专项。'
