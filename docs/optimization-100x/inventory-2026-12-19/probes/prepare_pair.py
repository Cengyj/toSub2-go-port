#!/usr/bin/env python3
"""Recreate the two measured source snapshots in a new directory.

No network access, repository reset or writes to the source tree. Only the
files in the recorded build manifest are copied. Run on a trusted release.
"""
import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess


def digest(data):
    return hashlib.sha256(data).hexdigest()


def manifest_digest(files):
    return digest(json.dumps(dict(sorted(files.items())), ensure_ascii=False, indent=1).encode())


def checked(base, rel):
    if not rel or Path(rel).is_absolute() or '..' in Path(rel).parts or '.git' in Path(rel).parts:
        raise ValueError('unexpected path in manifest')
    path = base / rel
    if path.resolve() != path:
        raise ValueError('unexpected link in source tree: ' + rel)
    return path


def inspect(tree, files):
    actual = {str(p.relative_to(tree)) for p in tree.rglob('*') if p.is_file()}
    if actual != set(files):
        raise ValueError('snapshot file set differs')
    for rel, expected in files.items():
        path = checked(tree, rel)
        if digest(path.read_bytes()) != expected:
            raise ValueError('unexpected file contents: ' + rel)


def apply(tree, patch, reverse):
    direction = ['--reverse'] if reverse else []
    # Run only inside the disposable copy. Avoid consulting user filters.
    env = {k: v for k, v in os.environ.items() if not k.startswith('GIT_')}
    env.update(GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull,
               GIT_CEILING_DIRECTORIES=str(tree.parent))
    base = ['git', 'apply', '--no-index', '--whitespace=nowarn', *direction]
    for extra in (['--check'], []):
        subprocess.run(base + extra + ['-'], cwd=tree, input=patch, env=env, check=True)


def trial_files(manifest):
    """Expand and check the hash chain, independently of materializing a tree."""
    existing = {'after': manifest['after']}
    for step in manifest['trials']:
        name = step['name']
        if not re.fullmatch('stage[1-9][0-9]*', name) or name in existing:
            raise ValueError('unexpected intermediate snapshot')
        parent = step['parent']
        if parent not in existing:
            raise ValueError('unknown parent for ' + name)
        original = existing[parent]
        expected = dict(original)
        for rel, value in step['files'].items():
            if value is None:
                del expected[rel]
            else:
                expected[rel] = value
        if manifest_digest(expected) != step['manifest_sha256']:
            raise ValueError('unexpected file manifest for ' + name)
        existing[name] = expected
    return existing


def trials(out, bundle, manifest, round_trip):
    """Reconstruct intermediate experiment trees only on explicit request."""
    versions = trial_files(manifest)
    for step in manifest['trials']:
        name, parent = step['name'], step['parent']
        original, expected = versions[parent], versions[name]
        for rel in step['files']:
            checked(out/name, rel)
        patch = gzip.decompress((bundle/(name+'.patch.gz')).read_bytes())
        if digest(patch) != step['patch_sha256']:
            raise ValueError('unexpected patch for ' + name)
        tree = out / name
        shutil.copytree(out/parent, tree)
        apply(tree,patch,True)
        inspect(tree,expected)
        if round_trip:
            apply(tree,patch,False)
            inspect(tree,original)
            apply(tree,patch,True)
            inspect(tree,expected)
        print(name, len(expected), 'files verified in', tree)


def destination(src, requested):
    # Resolve trusted parent aliases (e.g. macOS /tmp), but never follow a
    # pre-existing output link or write inside a case alias of the source.
    if requested.is_symlink():
        raise ValueError('choose a new directory outside the project')
    out = requested.resolve()
    if out.exists() or any(parent.exists() and parent.samefile(src) for parent in out.parents):
        raise ValueError('choose a new directory outside the project')
    return out


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--src', type=Path, default=Path.cwd(), help='unmodified finished project')
    p.add_argument('--bundle', type=Path, default=Path(__file__).resolve().parents[1] / 'evidence' / 'source')
    output = p.add_mutually_exclusive_group(required=True)
    output.add_argument('--out', type=Path, help='new directory outside the project')
    output.add_argument('--manifest-for', metavar='STAGE',
                        help='only print before/after file hashes for one named snapshot')
    p.add_argument('--round-trip', action='store_true', help='verify forward and reverse patches a second time')
    p.add_argument('--with-trials', action='store_true', help='also reconstruct named intermediate experiment snapshots')
    args = p.parse_args()
    os.umask(0o077)
    manifest = json.loads((args.bundle / 'source.json').read_text(encoding='utf-8'))
    for side in ('before','after'):
        if manifest_digest(manifest[side]) != manifest[side+'_manifest_sha256']:
            raise ValueError('unexpected '+side+' manifest')
    if args.manifest_for is not None:
        if args.with_trials or args.round_trip:
            p.error('snapshot checks require --out')
        versions = trial_files(manifest)
        if args.manifest_for not in versions:
            p.error('unknown snapshot name')
        print(json.dumps(dict(before=manifest['before'], after=versions[args.manifest_for])))
        return
    src = args.src.resolve(strict=True)
    out = destination(src, args.out)
    patch = gzip.decompress((args.bundle / 'changes.patch.gz').read_bytes())
    if digest(patch) != manifest['patch_sha256']:
        raise ValueError('unexpected patch digest')
    before, after = out/'before', out/'after'
    out.mkdir(parents=True)
    after.mkdir()
    for rel, expected in manifest['after'].items():
        path = checked(src, rel)
        dst = checked(after, rel)
        if not path.is_file() or digest(path.read_bytes()) != expected:
            raise ValueError('input differs from finished snapshot: ' + rel)
        dst.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(path, dst)
        dst.chmod(0o700 if rel in manifest['executable'] else 0o600)
    inspect(after, manifest['after'])
    shutil.copytree(after, before)
    apply(before, patch, True)
    inspect(before, manifest['before'])
    if args.round_trip:
        apply(before, patch, False)
        inspect(before, manifest['after'])
        apply(before, patch, True)
        inspect(before, manifest['before'])
    for name, root in [('before',before), ('after',after)]:
        print(name, len(manifest[name]), 'files verified in', root)
    if args.with_trials:
        trials(out,args.bundle,manifest,args.round_trip)


if __name__ == '__main__':
    main()
