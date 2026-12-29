"""Trusted inline Jenkins guard for the dedicated Matpool reporter."""
import json
import os
import subprocess
from pathlib import Path

GENERAL = 'ai-token-report-1.0.0'
TARGET = 'ope12886-report'
REPO = 'oci://swr.cn-east-3.myhuaweicloud.com/tob/higress-ai-token-report@sha256:'
OLD = REPO + '1a914e7d97550a62de86c7be0fbee83f1961e6c01e847564d364a78cad37a6ca'
# PREF build 18, commit e19b4b4f0df9aded29a3a7e1838cf5cc90476f1d.
TESTED = REPO + 'e78daa9c362054209c86ba8f280f7a144a3de44486467e48682207fbd46babcc'


def kubectl(*args):
    return subprocess.check_output(['kubectl', '-n', 'higress-system', '--request-timeout=30s',
                                    *args], stderr=subprocess.PIPE).decode().strip()


def read(name):
    version, url = kubectl('get', 'wasmplugin', name, '-o',
                           'jsonpath={.metadata.resourceVersion} {.spec.url}').split()
    return version, url


def change(version, old, new):
    patch = [{'op': 'test', 'path': '/metadata/resourceVersion', 'value': version},
             {'op': 'test', 'path': '/spec/url', 'value': old},
             {'op': 'replace', 'path': '/spec/url', 'value': new}]
    return kubectl('patch', 'wasmplugin', TARGET, '--type=json', '-p', json.dumps(patch),
                   '-o', 'jsonpath={.metadata.resourceVersion}')


def verify(version, url, general):
    kubectl('rollout', 'status', 'deployment/higress-gateway', '--timeout=120s')
    if read(TARGET) != (version, url) or read(GENERAL) != general:
        raise RuntimeError('Plugin readback mismatch')


def run():
    action = os.environ['ACTION']
    general = read(GENERAL)
    version, old = read(TARGET)
    if general[1] != OLD or old not in (OLD, TESTED):
        raise ValueError('Unexpected reporter digest')
    before = {GENERAL: general, TARGET: (version, old)}
    Path('evidence/before.json').write_text(json.dumps(before))
    if action == 'preflight':
        verify(version, old, general)
        return
    if os.environ['CONFIRM_PRODUCTION'] != 'true' or os.environ['EXPECTED_VERSION'] != version:
        raise ValueError('Production confirmation and current resource version required')
    if action == 'promote' and old == OLD:
        new = TESTED
    elif action == 'rollback' and old == TESTED:
        new = OLD
    else:
        raise ValueError('Invalid action or current digest')
    applied = change(version, old, new)
    try:
        verify(applied, new, general)
        Path('evidence/after.json').write_text(json.dumps({GENERAL: general, TARGET: (applied, new)}))
    except Exception:
        if action == 'promote':
            if read(TARGET) != (applied, new):
                raise RuntimeError('Target changed after patch. Inspect before restoring.')
            restored = change(applied, new, old)
            verify(restored, old, general)
        raise


if __name__ == '__main__':
    run()
