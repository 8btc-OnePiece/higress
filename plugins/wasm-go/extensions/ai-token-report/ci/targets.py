"""Jenkins test release guard. Embedded in the trusted job, never loaded from build input."""
import json
import os
import re
import subprocess
import sys
from pathlib import Path

NAMES = {'general': 'ai-token-report-1.0.0', 'matpool': 'ope12886-report'}


def check(url):
    if not re.fullmatch('oci://' + re.escape(os.environ['IMAGE_REPO']) + '@sha256:[0-9a-f]{64}', url):
        raise ValueError('Expected immutable plugin digest')
    return url


def kubectl(*args):
    return subprocess.check_output(['kubectl', '-n', os.environ['NS'], *args]).decode()


def current(name):
    return json.loads(kubectl('get', 'wasmplugin', name, '-o', 'json'))


def change(name, old, new):
    patch = [{'op': 'test', 'path': '/spec/url', 'value': old},
             {'op': 'replace', 'path': '/spec/url', 'value': new}]
    kubectl('patch', 'wasmplugin', name, '--type=json', '-p', json.dumps(patch))


def run(apply):
    env = os.environ
    target = env['REPORT_TARGET']
    targets = list(NAMES) if target == 'both' else [target]
    action = env['ACTION']
    before, after = {}, {}
    for key in targets:
        name = NAMES[key]
        prefix = 'MATPOOL_' if key == 'matpool' else ''
        old = check(env[prefix + 'EXPECTED_URL'])
        if current(name)['spec']['url'] != old:
            raise RuntimeError(name + ' changed before release')
        before[name] = old
        if action == 'rollback':
            after[name] = check(env[prefix + 'ROLLBACK_URL'])
        elif apply and action == 'deploy':
            after[name] = check('oci://' + Path('evidence/image-digest.txt').read_text().strip())
    if not apply:
        Path('evidence/previous-urls.json').write_text(json.dumps(before))
        print('Verified', list(before))
        return
    if before != json.loads(Path('evidence/previous-urls.json').read_text()):
        raise RuntimeError('Preflight mismatch')
    changed = []
    try:
        for name, old in before.items():
            if old != after[name]:
                change(name, old, after[name])
                changed.append(name)
        for name, url in after.items():
            if current(name)['spec']['url'] != url:
                raise RuntimeError(name + ' failed readback')
        kubectl('rollout', 'status', 'deployment/higress-gateway', '--timeout=120s')
        Path('evidence/deployed-urls.json').write_text(json.dumps(after))
        print('Verified', after)
    except Exception:
        for name in reversed(changed):
            try:
                change(name, after[name], before[name])
                if current(name)['spec']['url'] != before[name]:
                    raise RuntimeError('Unexpected digest after restore')
            except Exception:
                print('Manual verification required:', name, file=sys.stderr)
        raise


if __name__ == '__main__':
    run(sys.argv[1] == 'apply')
