import copy
import sys
from pathlib import Path
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from delivery_core import DeliveryError
from upstream_usage_monitor_upgrade import MIGRATIONS, UsageMonitorUpgrade, contract_for_release


class UsageMonitorUpgradeTests(unittest.TestCase):
    def setUp(self):
        self.policy = UsageMonitorUpgrade(contract_for_release())
        self.common = {
            'as_of': 'fixed',
            'clocks': [],
            'immutable': {},
            'durable_ids': {},
            'requests': [],
            'access': {},
        }

    def test_accepts_migration_already_committed_before_program_retry(self):
        name, checksum = next(iter(MIGRATIONS.items()))
        before = copy.deepcopy(self.common)
        before['migrations'] = [
            {'filename': '001_init.sql', 'checksum': 'old'},
            {'filename': name, 'checksum': checksum},
        ]
        self.policy.assert_preserved(before, copy.deepcopy(before))

    def test_rejects_present_migration_with_wrong_runner_checksum(self):
        name, _ = next(iter(MIGRATIONS.items()))
        before = copy.deepcopy(self.common)
        before['migrations'] = [{'filename': name, 'checksum': 'wrong'}]
        with self.assertRaises(DeliveryError):
            self.policy.assert_preserved(before, copy.deepcopy(before))


if __name__ == '__main__':
    unittest.main()
