#!/usr/bin/env python3
"""Run synthetic native Linux tests with a local Docker engine and no base image."""
import argparse
import io
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import tarfile
import tempfile

PACKAGES = ('privatefile', 'credentials', 'inventory', 'inventoryremote', 'replenish')
# Optional release checks. The console image only contains binaries, so
# restrict this package to the two self-contained admission tests.
MAINTENANCE = ('maintenance','console')
REQUIRED = {
    'maintenance': ('TestMaintenanceLocalPauseRequiresDurableConfirmation',
                    'TestMaintenanceSharedLeaseProcessExit', 'TestMaintenancePersistenceFailuresKeepAdmissionPaused'),
    'console': ('TestMaintenanceHTTPClosesAdmissionAndDrainsExistingPrompt',
                'TestMaintenanceDrainNeedsIdleSampleAndIdleLease'),
    'credentials': ('TestFileKeySurvivesProcessRestart', 'TestFileKeyRejectsCiphertextSubstitutionAndTamper',
                    'TestFileKeyMissingOrChangedRefusesReadWriteDeleteAndReinitialize'),
    'inventory': ('TestInventoryNativeStoreRestart','TestInventoryBackupRestoreAcrossInterruptedDispatch',
                  'TestPublicInventoryListSearchAndPageParity','TestStateReadRechecksEveryAncestor'),
    'privatefile': ('TestLinuxVersionRefusesAmbiguousTimestampTicks','TestLinuxVersionLookupParity',
                    'TestDurableWriteReleasesTemporaryNameAtReplacement'),
    'replenish': ('TestRunHistoryStatusReadsJournalBehindHint','TestTargetStockDifferential',
                  'TestObservationStorageSmallAndLarge','TestLinuxRunNameOrder',
                  'TestRunDirectoryUnavailableAndRestored','TestInspectionUpdateMatchesRestart'),
}

def run(args, work):
    docker = shutil.which('docker')
    socket = args.socket.resolve()
    if not docker or not socket.is_socket():
        raise SystemExit('a local Docker Unix socket is required')
    env = {k:v for k,v in os.environ.items() if not k.startswith(('SUB2API_', 'TOSUB2_', 'DOCKER_', 'AUDIT_'))}
    env.update(GOPROXY="off", GOWORK="off")
    for key in ('GOPATH','GOCACHE','GOMODCACHE'):
        env[key]=subprocess.check_output(['go','env',key],cwd=args.src,text=True,env=env).strip()
    env.update(HOME=str(work),TMPDIR=str(work)+'/',GOOS='linux',GOARCH=args.arch,CGO_ENABLED='0',
               GOMAXPROCS='3',GOGC='100',GOFLAGS='-p=2',GOPROXY='off',TZ='UTC')
    docker_env={'PATH':env['PATH'],'HOME':str(work),'DOCKER_CONFIG':str(work/'client')}
    (work/'client').mkdir()
    def engine(*command, **options):
        return subprocess.run([docker,'--host','unix://'+str(socket),*command],
                              env=docker_env,check=True,**options)
    packages = args.packages.split(',')
    if not set(packages).issubset(PACKAGES + MAINTENANCE) or len(set(packages))!=len(packages):
        raise ValueError('unexpected test package')
    platform='linux/'+args.arch
    for pkg in packages:
        print('compile',platform,pkg,flush=True)
        subprocess.run(['go','test','-c','-o',str(work/(pkg+'.test')),'./internal/'+pkg],
                       env=env,cwd=args.src,check=True)
    # Only static Go test binaries enter this temporary image. Private test
    # roots (including the generated file key) live solely on the tmpfs.
    archive=work/'tests.tar'
    with tarfile.open(archive,'w') as tar:
        for name in ('tmp','tests'):
            meta=tarfile.TarInfo(name)
            meta.type=tarfile.DIRTYPE
            meta.mode=0o1777 if name=='tmp' else 0o555
            tar.addfile(meta)
        for pkg in packages:
            f=work/(pkg+'.test')
            meta=tarfile.TarInfo('tests/'+f.name)
            meta.mode=0o555
            meta.size=f.stat().st_size
            with f.open('rb') as fp:
                tar.addfile(meta,fp)
    nonce='inventory-test-'+secrets.token_hex(12)
    with archive.open('rb') as fp:
        image=engine('image','import','--platform='+platform,'--message='+nonce,'-',
                     stdin=fp,stdout=subprocess.PIPE).stdout.decode().strip()
    if not re.fullmatch('sha256:[0-9a-f]{64}',image):
        raise RuntimeError('unexpected response from docker image import')
    failed=[]
    try:
        for pkg in packages:
            print('run',platform,pkg,flush=True)
            args_run=['run','--rm','--pull=never','--platform='+platform,'--network=none','--read-only',
                      '--tmpfs=/tmp:rw,nosuid,nodev,noexec,size=768m,mode=1777','--user=65534:65534',
                      '--cap-drop=ALL','--security-opt=no-new-privileges','--pids-limit=128','--cpus=3',
                      '--memory=1536m','--memory-swap=1536m','--log-driver=none','--workdir=/tmp',
                      '--env=HOME=/tmp','--env=TMPDIR=/tmp','--env=TZ=UTC','--env=GOMAXPROCS=3']
            if pkg=='inventory':
                args_run+=['--env=TOSUB2_INVENTORY_BACKUP_LINUX=1','--env=TOSUB2_INVENTORY_NATIVE=1']
            args_run+=['--entrypoint=/tests/'+pkg+'.test',image,'-test.v','-test.timeout=45m']
            if pkg == 'console':
                args_run.append('-test.run=^(' + '|'.join(REQUIRED[pkg]) + ')$')
            try:
                out=engine(*args_run,stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True).stdout
            except subprocess.CalledProcessError as error:
                out=error.stdout
                failed.append(pkg)
            print(out,flush=True)
            hits=set(re.findall(r'^--- PASS: (\w+) ',out,re.M))
            if not hits or any(test not in hits for test in REQUIRED.get(pkg,())):
                failed.append(pkg)
            print('PACKAGE',pkg,'passed',len(hits),'skipped',len(re.findall('^--- SKIP:',out,re.M)),flush=True)
    finally:
        # Never prune the host or remove an image that predated this process.
        engine('image','rm',image,stdout=subprocess.DEVNULL)
        print('temporary test image removed',flush=True)
    if failed:
        raise SystemExit('failed or incomplete: '+', '.join(sorted(set(failed))))

if __name__=='__main__':
    parser=argparse.ArgumentParser()
    parser.add_argument('--src',type=Path,required=True)
    parser.add_argument('--socket',type=Path,required=True)
    parser.add_argument('--arch',choices=('arm64','amd64'),default='arm64')
    parser.add_argument('--packages',default=','.join(PACKAGES),
                        help='Comma-separated package list. Optional console runs only the maintenance admission tests.')
    args=parser.parse_args()
    args.src=args.src.resolve()
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix='inventory-linux-test-') as path:
        run(args,Path(path))
