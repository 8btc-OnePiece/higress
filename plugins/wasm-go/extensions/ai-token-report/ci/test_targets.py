import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import targets


class TestRelease(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.addCleanup(os.chdir, os.getcwd())
        os.chdir(tmp.name)
        Path('evidence').mkdir()
        self.a, self.b, self.c = ['oci://repo@sha256:' + i * 64 for i in 'abc']
        Path('evidence/image-digest.txt').write_text(self.c[6:])
        self.x, self.y = targets.NAMES.values()
        self.live = {self.x: self.a, self.y: self.b}
        for mock in [patch.dict(os.environ, ACTION='deploy', REPORT_TARGET='both', IMAGE_REPO='repo',
                                EXPECTED_URL=self.a, MATPOOL_EXPECTED_URL=self.b),
                     patch.object(targets, 'current', lambda n: {'spec': {'url': self.live[n]}}),
                     patch.object(targets, 'kubectl'), patch.object(targets, 'change', self.change)]:
            mock.start()
            self.addCleanup(mock.stop)

    def change(self, name, old, new):
        if self.live[name] != old:
            raise RuntimeError('conflict')
        self.live[name] = new

    def test_single(self):
        for target in targets.NAMES:
            os.environ['REPORT_TARGET'] = target
            self.live = {self.x: self.a, self.y: self.b}
            expected = dict(self.live)
            expected[targets.NAMES[target]] = self.c
            targets.run(False)
            targets.run(True)
            self.assertEqual(expected, self.live)

    def test_both_and_rollback(self):
        targets.run(False)
        targets.run(True)
        self.assertEqual(set(self.live.values()), {self.c})
        os.environ.update(ACTION='rollback', EXPECTED_URL=self.c, MATPOOL_EXPECTED_URL=self.c,
                          ROLLBACK_URL=self.a, MATPOOL_ROLLBACK_URL=self.b)
        targets.run(False)
        targets.run(True)
        self.assertEqual(self.live, {self.x: self.a, self.y: self.b})

    def test_conflict(self):
        targets.run(False)
        def race(name, old, new):
            if name == self.y:
                self.live[name] = self.a
            self.change(name, old, new)
        with patch.object(targets, 'change', race), self.assertRaises(RuntimeError):
            targets.run(True)
        self.assertEqual(self.live, {self.x: self.a, self.y: self.a})

    def test_stale(self):
        os.environ['MATPOOL_EXPECTED_URL'] = self.a
        with self.assertRaises(RuntimeError):
            targets.run(False)
        self.assertEqual(self.live, {self.x: self.a, self.y: self.b})
