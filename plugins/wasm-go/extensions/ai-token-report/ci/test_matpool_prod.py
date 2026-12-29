import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import matpool_prod as release


class TestMatpoolProd(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.addCleanup(os.chdir, os.getcwd())
        os.chdir(tmp.name)
        Path('evidence').mkdir()
        self.live = {release.GENERAL: ['10', release.OLD], release.TARGET: ['20', release.OLD]}
        self.writes = []
        self.fail_rollout = False
        self.after_change = lambda: None
        for ctx in [patch.object(release, 'kubectl', self.kube),
                    patch.dict(os.environ, ACTION='preflight', EXPECTED_VERSION='', CONFIRM_PRODUCTION='false')]:
            ctx.start()
            self.addCleanup(ctx.stop)

    def kube(self, verb, kind, name, *args):
        if verb == 'rollout':
            if self.fail_rollout:
                self.fail_rollout = False
                raise RuntimeError('rollout')
            return
        self.assertEqual(kind, 'wasmplugin')
        version, url = self.live[name]
        if verb == 'patch':
            self.assertEqual(name, release.TARGET)
            ops = json.loads(args[args.index('-p') + 1])
            self.assertEqual([(op['op'], op['path']) for op in ops], [
                ('test', '/metadata/resourceVersion'), ('test', '/spec/url'), ('replace', '/spec/url')])
            self.assertEqual([op['value'] for op in ops[:2]], [version, url])
            self.writes.append(ops[-1]['value'])
            applied = str(int(version) + 1)
            self.live[name] = [applied, ops[-1]['value']]
            self.after_change()
            return applied
        self.assertEqual(verb, 'get')
        return version + ' ' + url

    def run_write(self, action='promote', version='20'):
        os.environ.update(ACTION=action, CONFIRM_PRODUCTION='true', EXPECTED_VERSION=version)
        release.run()

    def test_read_only_then_promote_then_rollback(self):
        release.run()
        self.assertEqual(self.writes, [])
        self.assertEqual(json.loads(Path('evidence/before.json').read_text())[release.TARGET][0], '20')
        self.run_write()
        self.run_write('rollback', '21')
        self.assertEqual(self.writes, [release.TESTED, release.OLD])
        self.assertEqual(self.live[release.GENERAL], ['10', release.OLD])

    def test_fail_closed(self):
        for action, flag, version in [('deploy', 'true', '20'), ('rollback', 'true', '20'),
                                      ('promote', 'false', '20'), ('promote', 'true', ''),
                                      ('promote', 'true', '19')]:
            os.environ.update(ACTION=action, CONFIRM_PRODUCTION=flag, EXPECTED_VERSION=version)
            with self.assertRaises(ValueError):
                release.run()
        self.assertEqual(self.writes, [])

    def test_unreviewed_url(self):
        for name in self.live:
            with patch.dict(self.live, {name: [self.live[name][0], 'oci://other:latest']}):
                with self.assertRaises(ValueError):
                    self.run_write()
        self.assertEqual(self.writes, [])

    def test_restore_only_on_failed_promotion(self):
        self.fail_rollout = True
        with self.assertRaisesRegex(RuntimeError, 'rollout'):
            self.run_write()
        self.assertEqual(self.writes, [release.TESTED, release.OLD])
        self.live[release.TARGET] = ['23', release.TESTED]
        self.fail_rollout = True
        with self.assertRaisesRegex(RuntimeError, 'rollout'):
            self.run_write('rollback', '23')
        self.assertEqual(self.writes[-1], release.OLD)

    def test_general_drift(self):
        self.after_change = lambda: self.live.update({release.GENERAL: ['11', release.OLD]})
        with self.assertRaisesRegex(RuntimeError, 'readback'):
            self.run_write()
        self.assertEqual(self.writes, [release.TESTED, release.OLD])

    def test_target_drift_never_overwrites_concurrent_edit(self):
        self.fail_rollout = True

        def concurrent_edit():
            self.live[release.TARGET][0] = '42'
        self.after_change = concurrent_edit
        with self.assertRaisesRegex(RuntimeError, 'changed'):
            self.run_write()
        self.assertEqual(self.writes, [release.TESTED])
