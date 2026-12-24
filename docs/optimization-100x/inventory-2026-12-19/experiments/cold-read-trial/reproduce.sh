#!/bin/bash
# The caller provides control source roots and invokes this under its
# normal performance lock. No product files are edited or executed.
set -euo pipefail
umask 077
if (( $# != 2 )); then echo "Usage: bash reproduce.sh /path/to/opening /path/to/stage17" >&2; exit 2; fi
if [ "$(uname -s)" != Darwin ]; then echo "The measured path is Darwin-specific." >&2; exit 2; fi
SRC="$(cd "$(dirname "$0")" && pwd)"
OPENING="$(cd "$1" && pwd)"
STAGE="$(cd "$2" && pwd)"
export R="$(mktemp -d "$SRC/recheck.XXXXXX")"
export GOFLAGS="-p=2" GOMAXPROCS=3 GOGC=100 GOTOOLCHAIN=go1.27.4 GOPROXY=off TZ=UTC
unset TOSUB2_INVENTORY_NATIVE TOSUB2_INVENTORY_SCALE TOSUB2_LEGACY_RUNTIME_TEST TOSUB2_INVENTORY_BACKUP_LINUX TOSUB2_CREDENTIAL_KEY_FILE TOSUB2_OUTPUT_ROOT
D="$R/cold17"
echo "$D"
mkdir -m 700 -p "$D/tmp" "$D/current" "$D/old"
for root in current old; do
 src="$STAGE"
 if [ "$root" == old ]; then src="$OPENING";fi
 cp -R "$src/internal" "$src/go.mod" "$src/go.sum" "$D/$root/"
 cp "$SRC/bench.gotxt" "$D/$root/internal/inventory/zz_cold_test.go"
done
cp "$SRC/instrument.py" "$SRC/summary.py" "$SRC/compare.py" "$D/"
cd "$D"
for variant in profile overlap raw verified mixed slim;do
 cp -R current "$variant"
 if [ "$variant" != profile ]; then
   (cd "$variant" && git apply --no-index "$SRC/$variant.patch")
 fi
done
mv slim/internal/inventory/zz_cold_test.go slim/internal/inventory/zz_cold_darwin_test.go
python3 -B instrument.py
/bin/bash "$SRC/run.sh"
python3 -B summary.py >base.txt
/bin/bash "$SRC/overlap-run.sh"
python3 -B summary.py overlap.log >overlap.txt
for tag in fast mixed slim;do
 /bin/bash "$SRC/$tag-run.sh"
 python3 -B compare.py "$tag" >"$tag.txt"
done
python3 -B summary.py slim.log slim >slim-all.txt
cp "$SRC/warm.py" .
/bin/bash "$SRC/warm-run.sh"
python3 -B warm.py >warm.txt
