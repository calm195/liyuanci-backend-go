"""本机启动入口只用替身测试，避免误启动消费者。"""
import json
from pathlib import Path
import unittest
from unittest.mock import patch

import development


class DevelopmentTest(unittest.TestCase):
    path = Path('/repo/configs/development.yaml')

    def test_same_configuration_only(self):
        listing = f"""
        11 /repo/bin/server -config {self.path}
        12 /repo/bin/worker -kind content -config={self.path}
        13 /repo/bin/worker -kind content -config {self.path} -dev-status
        14 /repo/bin/worker -config {self.path} -kind whispers
        15 /repo/bin/server -config /elsewhere/configs/development.yaml
        16 /repo/bin/worker -config {self.path} -kind content -check
        17 python3 scripts/manage.py run --config {self.path} --kind content
        18 /repo/bin/worker-monitor -kind content -config {self.path}
        19 /repo/bin/observer -config {self.path}
        """
        self.assertEqual(development.processes(self.path, listing), {'run': ['11'], 'worker': ['12']})

    @patch('development.ready', return_value=True)
    def test_missing_worker(self, _ready):
        self.assertFalse(development.healthy({'run': ['11'], 'worker': []}, 'local'))

    @patch('development.manage.command', return_value=['worker'])
    @patch('development.subprocess.check_output')
    def test_detection_wait(self, output, _command):
        for age, attention, ok in [(299, 0, True), (300, 0, False), (10, 1, False)]:
            row = dict(Kind='wish_review', Waiting=1, Oldest=age, Attention=attention)
            output.return_value = json.dumps(dict(Database='test', Enabled=1, Collecting=1, LastScan=None, Queue=[row]))
            self.assertEqual(development.backlog(self.path), ok)

    @patch('development.time.sleep')
    @patch('development.ready', return_value=True)
    @patch('development.backlog')
    @patch('development.launch')
    @patch('development.running', return_value={'run': ['1'], 'worker': ['2']})
    def test_reuse(self, _running, launch, _backlog, _ready, _sleep):
        development.supervise(self.path, 'local', [])
        launch.assert_not_called()
