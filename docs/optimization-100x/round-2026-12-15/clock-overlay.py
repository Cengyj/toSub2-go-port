#!/usr/bin/env python3
"""Increase only the loopback clock resolution for sub-millisecond rechecks."""
import json
from pathlib import Path
import sys

if __name__ == "__main__":
    source = Path(sys.argv[1]).resolve() / "internal/console/frontend_read_timing_test.go"
    target = Path(sys.argv[2]).resolve()
    content = source.read_text()
    csp = 'w.Header().Set("Content-Security-Policy",'
    setup = 's := localReadConsole(t, 10000, 1000)'
    if content.count(csp) != 1 or content.count(setup) != 1:
        raise SystemExit("unrecognized fixture")
    headers = """w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
        w.Header().Set("Cross-Origin-Embedder-Policy", "require-corp")
        """
    guard = '''assets["app.js"] = append([]byte("if(!window.crossOriginIsolated)throw new Error('unisolated clock');"),assets["app.js"]...)
    '''
    patched = target.with_suffix(".go")
    content = content.replace('t.Log(fmt.Sprintf("real-clock-us ',
                              't.Log("isolated-clock-confirmed")\n    t.Log(fmt.Sprintf("real-clock-us ')
    patched.write_text(content.replace(csp, headers + csp).replace(setup, guard + setup))
    target.write_text(json.dumps({"Replace": {str(source): str(patched)}}))
