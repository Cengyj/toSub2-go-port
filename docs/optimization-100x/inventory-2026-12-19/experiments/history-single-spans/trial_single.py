"""Reuse the full-interval experiment, keeping the original combined-page routing."""
import argparse
import os
from pathlib import Path
import subprocess
import sys
import tempfile

HERE = Path(__file__).resolve().parent


def replace(path, old, new):
    text = path.read_text()
    if text.count(old) != 1:
        raise ValueError('unexpected fixture in ' + path.name)
    path.write_text(text.replace(old, new))


def main():
    parser = argparse.ArgumentParser(add_help=False, allow_abbrev=False)
    parser.add_argument('--self-test', action='store_true')
    parser.add_argument('--common', type=Path, default=HERE.parent/'history-overflow')
    parser.add_argument('--full', type=Path, default=HERE.parent/'history-full-spans')
    opts, command = parser.parse_known_args()
    sys.path.insert(0, str(opts.full.resolve(strict=True)))
    import trial
    os.umask(0o077)
    with tempfile.TemporaryDirectory() as folder:
        work = Path(folder)
        trial.prepare(opts.common.resolve(strict=True), work)
        (work/'full-spans.patch').write_bytes((HERE/'single-spans.patch').read_bytes())
        driver = work / 'run.py'
        replace(driver, "{'run_ranges.go'})] if variant", "{'run_order.go','run_ranges.go','run_merge.go'})] if variant")
        replace(driver, "set(ga)==set(sa) and {k for k,v in sa.items() if ga[k]!=v}=={'run_ranges.go'}",
                "set(ga)==set(sa)|{'run_merge.go'} and {k for k,v in sa.items() if ga[k]!=v}=={'run_order.go','run_ranges.go'}")
        tests = work / 'test_overflow_summary.py'
        replace(tests, "'run_ranges.go':'baseline'", "'run_ranges.go':'baseline','run_order.go':'old'")
        replace(tests, "'run_ranges.go':'variant'", "'run_ranges.go':'variant','run_order.go':'new','run_merge.go':'guard'")
        replace(work/'overflow.gotxt', 'labelBytes := 0',
                'if expectedGap {\n\t\t\tflag := reflect.ValueOf(idx.large).Elem().FieldByName("singleOnly")\n\t\t\tif !flag.IsValid() || flag.Kind() != reflect.Bool || !flag.Bool() {\n\t\t\t\tt.Fatal("unexpected merged range")\n\t\t\t}\n\t\t}\n\t\tlabelBytes := 0')
        cmd = [sys.executable, '-B'] + ([] if __debug__ else ['-O'])
        if opts.self_test:
            if command:
                parser.error('--self-test does not take measurement arguments')
            subprocess.run(cmd + ['-m','unittest','-v',tests.name], cwd=work, check=True)
        else:
            subprocess.run(cmd + [str(driver)] + command, check=True)


if __name__ == '__main__':
    main()
