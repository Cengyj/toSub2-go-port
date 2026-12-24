#!/usr/bin/env python3
"""Read-only preflight by default. Root runs --execute after reviewing test results.

No automatic rollback, resume on failure, or volume deletion. All snapshots and
logs stay beside this script. Helpers never pull images or access remote networks
except the probe joining this console's existing network namespace.
"""
import argparse
import fcntl
import hashlib
import io
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys
import tarfile
import time
import uuid

BASE = Path(__file__).resolve().parent
ROOT = Path('/Users/ceng/Downloads/toSub2-go-port-2026.11.17')
CONSOLE = 'tosub2-go-console-1'
CANDIDATE = 'tosub2-go:credential-observations-20261223'
CANDIDATE_ID = 'sha256:5486e15927c653b815e0d1aa4762924bd7e6c6f73ee1c2a067284d43feb92956'
OLD_IMAGE = 'sha256:a119baaf6cfefee5c7f498c241ddb9807b224d16f1666b03f38eaca18ae504e4'
BINARY_SHA = '3dd529af70476ae104bda5e44845cfe36ca46d9968bb84a744eabee687e0cb8d'
ROLLBACK = 'tosub2-go:rollback-20261223-credential-observations'
VOLUMES = {'data': 'tosub2-go_console-data', 'key': 'tosub2-go_console-key'}
BACKUPS = {kind: 'tosub2-go-backup-20261223-credential-observations-' + kind for kind in VOLUMES}
COMPOSE = ['docker', 'compose', '-p', 'tosub2-go', '-f', str(ROOT / 'compose.yaml')]
ENV = dict(os.environ, TOSUB2_DOCKER_PORT='4399')
STATE = {}
RUN_ID = uuid.uuid4().hex[:12]


def check(condition, message):
    if not condition:
        raise RuntimeError(message)


def save(name, data):
    temporary = BASE / (name + '.tmp')
    with temporary.open('w') as stream:
        json.dump(data, stream, ensure_ascii=False, indent=2)
        stream.write('\n')
        stream.flush()
        os.fsync(stream.fileno())
    temporary.replace(BASE / name)


def log(message):
    line = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()) + ' ' + message
    print(line, flush=True)
    with (BASE / 'deploy.log').open('a') as stream:
        stream.write(line + '\n')


def stage(name):
    STATE['stage'] = name
    save('deployment-state.json', STATE)
    log('STAGE ' + name)


def run(arguments, timeout=60, optional=False, output=False):
    log('RUN ' + shlex.join(arguments))
    process = subprocess.Popen(arguments, cwd=ROOT, env=ENV, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    deadline = time.monotonic() + timeout
    while True:
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            process.kill()
            process.communicate()
            raise RuntimeError('Command timed out; inspect any named helper before retrying: ' + shlex.join(arguments))
        try:
            stdout, stderr = process.communicate(timeout=min(15, remaining))
            break
        except subprocess.TimeoutExpired:
            log('WAIT ' + arguments[0] + ' is still running')
    if output:
        for payload in (stdout, stderr):
            if payload:
                log(payload.decode('utf-8', errors='replace').rstrip())
    if process.returncode and not optional:
        detail = stderr.decode('utf-8', errors='replace').strip()
        raise RuntimeError('Command exited ' + str(process.returncode) + ': ' + shlex.join(arguments) + ('\n' + detail if detail else ''))
    return process.returncode, stdout


def inspect(kind, name, optional=False):
    code, raw = run(['docker', kind, 'inspect', name], optional=optional)
    return None if code else json.loads(raw)[0]


def digest(path):
    with path.open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest() if hasattr(hashlib, 'file_digest') else hashlib.sha256(stream.read()).hexdigest()



def current_sources():
    found = {}
    for folder in ['cmd', 'internal', 'web/src', 'web/vendor']:
        for source in (ROOT / folder).rglob('*'):
            if not source.is_file() or 'dist' in source.parts or source.name.endswith('_test.go'):
                continue
            if folder in ['cmd', 'internal'] and source.suffix not in ('.go', '.js'):
                continue
            found[str(source.relative_to(ROOT))] = digest(source)
    for name in ['go.mod', 'go.sum', 'web/index.html', 'docs/pure-go-runtime/THIRD_PARTY_NOTICES.txt', 'scripts/build-frontend.sh']:
        found[name] = digest(ROOT / name)
    return dict(sorted(found.items()))


def validate_container(container, expected_image):
    check(container['State']['Running'], 'console is not running')
    check(container['Image'] == expected_image, 'console image differs from the reviewed image')
    check(container['Config']['User'] == '10001:10001', 'unexpected console user')
    labels = container['Config']['Labels']
    check(labels.get('com.docker.compose.project') == 'tosub2-go' and labels.get('com.docker.compose.service') == 'console', 'wrong compose service')
    ports = container['NetworkSettings']['Ports'].get('4399/tcp')
    check(ports == [{'HostIp': '127.0.0.1', 'HostPort': '4399'}], 'console must bind only localhost:4399')
    mounts = {entry['Destination']: entry for entry in container['Mounts']}
    for destination, kind, writable in [('/data', 'data', True), ('/run/tosub2-secrets', 'key', False)]:
        entry = mounts.get(destination, {})
        check(entry.get('Type') == 'volume' and entry.get('Name') == VOLUMES[kind] and entry.get('RW') == writable, 'unexpected mount at ' + destination)
    return {'container': CONSOLE, 'id': container['Id'], 'image': container['Image'], 'port': 4399,
            'health': container['State'].get('Health', {}).get('Status'), 'volumes': VOLUMES}


def running_volume_users():
    users = set()
    for volume in VOLUMES.values():
        _, raw = run(['docker', 'ps', '--filter', 'volume=' + volume, '--format', '{{.Names}}'])
        users.update(raw.decode().split())
    return users


def validate_build():
    metadata = json.loads((BASE / 'build-metadata.json').read_text())
    manifest_path = BASE / 'build-source-manifest.tsv'
    check(digest(manifest_path) == metadata['sourceManifestSHA256'], 'build manifest digest changed')
    entries = [line.split('\t', 1) for line in manifest_path.read_text().splitlines() if line]
    check(len(entries) == metadata['sourceFileCount'] and len({entry[1] for entry in entries}) == len(entries), 'build manifest file count or uniqueness changed')
    check(current_sources() == {relative: expected for expected, relative in entries}, 'source file set or contents changed since build')
    for expected, relative in entries:
        path = (ROOT / relative).resolve()
        check(ROOT in path.parents and path.is_file(), 'missing or unsafe manifest path: ' + relative)
        check(digest(path) == expected, 'source changed since build: ' + relative)
    for relative, artifact in metadata['artifacts'].items():
        path = BASE / relative
        check(path.is_file() and path.stat().st_size == artifact['bytes'] and digest(path) == artifact['sha256'], 'build artifact changed: ' + relative)
    check(metadata['artifacts']['tosub2']['sha256'] == BINARY_SHA, 'binary is not the reviewed build')
    check(metadata['sourcesUnchangedDuringBuild'] is True, 'build provenance is not confirmed')
    check(all(metadata[key] == 0 for key in ['frontendBuildExitCode', 'resourceCheckExitCode', 'linuxArm64BuildExitCode', 'keyInitBuildExitCode']), 'a required build step failed')
    current_assets = {str(asset.relative_to(ROOT)): digest(asset) for folder in ['web/dist', 'cmd/tosub2/web/dist'] for asset in (ROOT / folder).rglob('*') if asset.is_file()}
    check(current_assets == metadata['frontendAssets'], 'frontend asset file set or contents changed since build')
    for relative, expected in metadata['frontendAssets'].items():
        check(digest(ROOT / relative) == expected, 'frontend artifact changed: ' + relative)
    return metadata


def preflight():
    check((BASE / 'probe').is_file() and os.access(BASE / 'probe', os.X_OK), 'probe missing or not executable')
    current = validate_container(inspect('container', CONSOLE), OLD_IMAGE)
    check(current['health'] == 'healthy', 'current console health is not healthy')
    check(running_volume_users() == {CONSOLE}, 'another running container uses a source volume')
    candidate = inspect('image', CANDIDATE)
    check(candidate['Id'] == CANDIDATE_ID, 'candidate tag differs from the reviewed image')
    check(candidate['Architecture'] == 'arm64', 'candidate architecture differs from probe/build')
    check(inspect('image', ROLLBACK, optional=True) is None, 'rollback tag already exists; refusing to replace it')
    for backup in BACKUPS.values():
        check(inspect('volume', backup, optional=True) is None, 'backup volume already exists: ' + backup)
    for volume in VOLUMES.values():
        inspect('volume', volume)
    helper = inspect('image', 'alpine:3.21')
    check(helper['Architecture'] == 'arm64', 'helper architecture differs from probe')
    _, raw = run(COMPOSE + ['config', '--format', 'json'])
    config = json.loads(raw)
    check(config['name'] == 'tosub2-go', 'wrong compose project')
    check(config['services']['console']['image'] == 'tosub2-go:local' and config['services']['credential-key-init']['image'] == 'tosub2-go:local', 'compose image targets changed')
    ports = config['services']['console']['ports']
    check(len(ports) == 1 and ports[0]['host_ip'] == '127.0.0.1' and str(ports[0]['published']) == '4399' and ports[0]['target'] == 4399, 'compose would publish a different port')
    check(all(config['volumes']['console-' + kind]['name'] == name for kind, name in VOLUMES.items()), 'compose volume targets changed')
    metadata = validate_build()
    result = dict(current, candidateImage=candidate['Id'], rollbackTag=ROLLBACK, backupVolumes=BACKUPS,
                  helperImage=helper['Id'], sourceManifestVerified=True, sourceFileCount=metadata['sourceFileCount'],
                  binarySHA256=BINARY_SHA, probeSHA256=digest(BASE / 'probe'), composeSHA256=digest(ROOT / 'compose.yaml'))
    save('deployment-preflight.json', result)
    return result, metadata


def helper_arguments(image, label, network='none', user='0:0'):
    return ['docker', 'run', '--rm', '--pull=never', '--name', 'tosub2-credential-observations-' + RUN_ID + '-' + label,
            '--network', network, '--read-only', '--security-opt', 'no-new-privileges:true', '--pids-limit', '64', '--user', user]


def probe(image, label, *flags):
    arguments = helper_arguments(image, label, 'container:' + CONSOLE, '10001:10001')
    arguments += ['--cap-drop=ALL', '--mount', 'type=bind,src=' + str(BASE / 'probe') + ',dst=/probe,readonly', '--entrypoint', '/probe', image, '-directory'] + list(flags)
    _, raw = run(arguments, timeout=90)
    snapshot = json.loads(raw)
    check(snapshot['health'].get('ok') is True, 'probe did not report healthy service')
    check(type(snapshot['maintenanceWasEnabled']) is bool, 'probe omitted original maintenance state')
    return snapshot


def validate_counts(snapshot):
    counts = snapshot['directoryCounts']
    check(counts.get('accounts') == snapshot['accountSummary']['total'] and counts.get('credentials') == snapshot['inventoryTotal'] and counts.get('total') == counts['accounts'] + counts['credentials'], 'paused probe counts are not a consistent snapshot')


def is_drained(snapshot):
    value = snapshot['maintenance']
    return value.get('enabled') is True and value.get('drained') is True and value.get('uncertain') is False and value.get('jobs', {}).get('admissionPaused') is True


def drained_snapshot(image, first, prefix):
    snapshot = first
    deadline = time.monotonic() + 180
    attempt = 0
    while not is_drained(snapshot):
        save(prefix + '-draining.json', snapshot)
        check(snapshot['maintenance'].get('enabled') is True, 'maintenance unexpectedly disabled while draining')
        check(time.monotonic() < deadline, 'drain deadline exceeded; service is left paused')
        time.sleep(2)
        attempt += 1
        snapshot = probe(image, prefix + '-drain-' + str(attempt))
    # Read again after the gate reports drained: the pause response can precede
    # the last accepted operation's persistence and our aggregate reads.
    settled = probe(image, prefix + '-settled')
    check(is_drained(settled), 'maintenance did not remain drained')
    validate_counts(settled)
    save(prefix + '.json', settled)
    return settled


def backup_volume(image, kind):
    source, backup = VOLUMES[kind], BACKUPS[kind]
    check(inspect('volume', backup, optional=True) is None, 'backup appeared before creation: ' + backup)
    run(['docker', 'volume', 'create', '--label', 'com.codex.deployment=' + RUN_ID, backup])
    created = inspect('volume', backup)
    check((created.get('Labels') or {}).get('com.codex.deployment') == RUN_ID, 'backup volume ownership is not confirmed')
    arguments = helper_arguments(image, 'backup-' + kind)
    arguments += ['--cap-drop=ALL', '--cap-add=CHOWN', '--cap-add=DAC_OVERRIDE', '--cap-add=FOWNER',
                  '--mount', 'type=volume,src=' + source + ',dst=/source,readonly',
                  '--mount', 'type=volume,src=' + backup + ',dst=/backup', '--entrypoint', '/bin/sh', image,
                  '-ec', 'cp -a /source/. /backup/\nsync\ndiff -qr /source /backup']
    run(arguments, timeout=300, output=True)
    return {'source': source, 'backup': backup, 'byteComparison': 'identical', 'copy': 'cp -a', 'runID': RUN_ID}


def compare_protected_files(image):
    arguments = helper_arguments(image, 'compare') + ['--cap-drop=ALL', '--cap-add=DAC_OVERRIDE']
    for kind in ['data', 'key']:
        arguments += ['--mount', 'type=volume,src=' + VOLUMES[kind] + ',dst=/live-' + kind + ',readonly',
                      '--mount', 'type=volume,src=' + BACKUPS[kind] + ',dst=/backup-' + kind + ',readonly']
    arguments += ['--entrypoint', '/bin/sh', image, '-ec',
                  'cmp -s /live-data/pool-monitor.json /backup-data/pool-monitor.json\ncmp -s /live-key/credential.key /backup-key/credential.key\nfor section in account-insights account-quality; do\n  if [ -d /backup-data/"$section" ]; then\n    test -d /live-data/"$section"\n    diff -qr /backup-data/"$section" /live-data/"$section"\n  fi\ndone']
    run(arguments)


def container_binary_digest():
    _, archive = run(['docker', 'cp', CONSOLE + ':/usr/local/bin/tosub2', '-'])
    with tarfile.open(fileobj=io.BytesIO(archive), mode='r:*') as bundle:
        files = [entry for entry in bundle.getmembers() if entry.isfile()]
        check(len(files) == 1, 'unexpected binary archive')
        return hashlib.sha256(bundle.extractfile(files[0]).read()).hexdigest()


def deploy(pre, metadata):
    stage('snapshot-before-pause')
    before = probe(pre['helperImage'], 'before')
    save('before-pause.json', before)
    STATE['originalMaintenanceEnabled'] = before['maintenance']['enabled']
    stage('pause-and-drain')
    paused = probe(pre['helperImage'], 'pause', '-pause')
    save('pause-request.json', paused)
    STATE['originalMaintenanceEnabled'] = paused['maintenanceWasEnabled']
    baseline = drained_snapshot(pre['helperImage'], paused, 'paused-before')
    STATE['baseline'] = {key: baseline[key] for key in ['accountSummary', 'inventoryTotal', 'inventoryCounts', 'directoryCounts', 'historyCounts', 'mode', 'target', 'policyVersion']}
    # Recheck the immutable reviewed inputs immediately before stopping service.
    validate_build()
    check(digest(ROOT / 'compose.yaml') == pre['composeSHA256'], 'compose file changed after preflight')
    validate_container(inspect('container', CONSOLE), OLD_IMAGE)
    stage('stop-console')
    run(COMPOSE + ['stop', '-t', '30', 'console'], timeout=60, output=True)
    check(not inspect('container', CONSOLE)['State']['Running'], 'console did not stop')
    check(not running_volume_users(), 'a source volume is still mounted by a running container')
    stage('backup-stopped-volumes')
    records = []
    for kind in ['data', 'key']:
        records.append(backup_volume(pre['helperImage'], kind))
        save('backups.json', records)
    check(not running_volume_users(), 'a source-volume writer appeared during backup')
    stage('preserve-rollback-image')
    check(inspect('image', ROLLBACK, optional=True) is None, 'rollback tag appeared before creation')
    run(['docker', 'tag', OLD_IMAGE, ROLLBACK])
    check(inspect('image', ROLLBACK)['Id'] == OLD_IMAGE, 'rollback tag mismatch')
    stage('start-candidate-paused')
    check(inspect('image', CANDIDATE)['Id'] == CANDIDATE_ID, 'candidate tag changed since preflight')
    run(['docker', 'tag', CANDIDATE_ID, 'tosub2-go:local'])
    run(COMPOSE + ['up', '-d', '--no-build', '--pull', 'never', '--wait', '--wait-timeout', '90', 'console'], timeout=120, output=True)
    current = validate_container(inspect('container', CONSOLE), CANDIDATE_ID)
    check(current['health'] == 'healthy', 'candidate console is not healthy')
    stage('verify-paused-candidate')
    first = probe(pre['helperImage'], 'candidate-pause', '-pause')
    save('candidate-pause-request.json', first)
    check(first['maintenanceWasEnabled'] is True, 'candidate did not inherit persisted maintenance; it has been paused again')
    after = drained_snapshot(pre['helperImage'], first, 'paused-after')
    for key, expected in STATE['baseline'].items():
        check(after[key] == expected, 'paused candidate differs from fresh baseline: ' + key)
    expected_assets = {'/' + path[len('web/dist/'):]: sha for path, sha in metadata['frontendAssets'].items() if path.startswith('web/dist/assets/') and path.endswith(('.js', '.css'))}
    check(after['assets'] == expected_assets, 'served frontend assets differ from the reviewed build')
    compare_protected_files(pre['helperImage'])
    binary_sha = container_binary_digest()
    check(binary_sha == BINARY_SHA, 'running binary differs from reviewed artifact')
    save('integrity.json', dict(current, countsAndHistoryUnchanged=True, modeTargetVersionUnchanged=True,
                               policyAndKeyByteIdentical=True, existingObservationDirectoriesByteIdentical=True, servedAssetsMatchBuild=True, binarySHA256=binary_sha,
                               originalMaintenanceEnabled=STATE['originalMaintenanceEnabled']))
    if STATE['originalMaintenanceEnabled'] is False:
        stage('restore-original-running-state')
        resumed = probe(pre['helperImage'], 'resume', '-resume')
        save('resumed-after.json', resumed)
        check(resumed['maintenance'].get('enabled') is False and resumed['maintenance'].get('uncertain') is False, 'resume was not confirmed; inspect maintenance before retrying')
    else:
        log('Original maintenance was enabled; retaining paused state.')
    STATE['completed'] = True
    stage('complete')
    log('4399 update verified; rollback image and both backup volumes retained.')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--execute', action='store_true', help='perform the reviewed deployment; default only checks prerequisites')
    args = parser.parse_args()
    os.umask(0o077)
    lock = (BASE / 'deployment.lock').open('a')
    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    if args.execute:
        check(not (BASE / 'deployment-state.json').exists(), 'an execution record already exists; review it manually before another deployment')
    pre, metadata = preflight()
    if not args.execute:
        log('Read-only preflight passed. No maintenance, container, image tag, or volume was changed.')
        return
    STATE.update(runID=RUN_ID, oldImage=OLD_IMAGE, candidateImage=CANDIDATE_ID, rollbackTag=ROLLBACK, backups=BACKUPS, completed=False)
    deploy(pre, metadata)


if __name__ == '__main__':
    try:
        main()
    except (Exception, KeyboardInterrupt) as error:
        failure = {'stage': STATE.get('stage', 'preflight'), 'error': str(error), 'runID': RUN_ID,
                   'automaticRollback': False, 'automaticDataRemoval': False, 'state': STATE}
        save('deployment-failure.json', failure)
        log('FAILED at ' + failure['stage'] + ': ' + str(error))
        sys.exit(1)
