"""连接预算包含重叠进程，不能把共享池再计一次。"""

import unittest

from pool_budget import budget


class PoolBudgetTests(unittest.TestCase):
    def test_overlap(self):
        pools = ["api:2:1:10", "content:4:1:10"]
        self.assertEqual(budget(100, 10, 10, pools)["remaining"], 0)
        self.assertFalse(budget(100, 10, 10, pools + ["host:2:1:10"])["within_budget"])

    def test_invalid(self):
        for bad in ["", "api:1:0:10", "api2:0:0:1", "owner:1:0:101", "api2:1:-1:1"]:
            with self.assertRaises(ValueError):
                budget(100, 10, 10, ["api:1:0:10", bad])
