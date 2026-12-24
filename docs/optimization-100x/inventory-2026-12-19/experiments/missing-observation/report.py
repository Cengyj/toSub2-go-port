"""Both status experiments use the same HTTP probe and report format."""
from pathlib import Path
from runpy import run_path
import sys

if __name__ == "__main__":
    here = Path(__file__).resolve().parent
    report = run_path(str(here.parent / "recent-status" / "report.py"))["report"]
    report(Path(sys.argv[1]) if len(sys.argv) > 1 else here / "results" / "results.jsonl")
