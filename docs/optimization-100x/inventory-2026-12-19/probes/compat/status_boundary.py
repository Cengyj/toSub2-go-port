#!/usr/bin/env python3
"""Exercise an interrupted latest-record hint and admission in a second process."""
from pathlib import Path
import argparse,json,os,subprocess,tempfile

def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--src',type=Path,required=True)
    root=parser.parse_args().src.resolve()
    source=Path(__file__).with_suffix('.gotxt').resolve()
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix='status-boundary-') as tmp:
        folder=Path(tmp)
        target=root/'internal/replenish/zz_audit_cross_process_status_test.go'
        if target.exists():
            raise SystemExit('unexpected existing test path')
        overlay=folder/'overlay.json'
        overlay.write_text(json.dumps({'Replace':{str(target):str(source)}}))
        env={k:v for k,v in os.environ.items() if not k.startswith(('TOSUB2_','SUB2API_','INVENTORY_STATUS_TEST_'))}
        for key in ('GOPATH','GOMODCACHE','GOCACHE'):
            env[key]=subprocess.check_output(['go','env',key],text=True,env=env,cwd=root).strip()
        env.update(HOME=tmp,XDG_CACHE_HOME=tmp+'/cache',TMPDIR=tmp+'/',GOPROXY='off',GOMAXPROCS='3',GOFLAGS='-p=2')
        subprocess.run(['go','test','-count=1','-race','-timeout=2m','-overlay='+str(overlay),'-v',
                        '-run=^TestInventoryStatusAcrossProcesses$','./internal/replenish'],env=env,cwd=root,check=True)

if __name__=='__main__':
    main()
