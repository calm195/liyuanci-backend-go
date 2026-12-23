"""用受控时钟核对触发、去重、缺测及恢复，禁止把合成敏感标记带入告警。"""
import unittest

from monitor import Monitor


class MonitorTest(unittest.TestCase):
    def setUp(self):
        self.events = []
        self.monitor = Monitor(self.events.append, 0)

    def record(self, at, event, **kwargs):
        self.monitor.record(dict(event=event, body="private-marker", **kwargs), at)

    def rules(self):
        self.assertNotIn("private-marker", str(self.events))
        return [(e["rule"], e["state"]) for e in self.events]

    def test_liveness(self):
        self.record(0, "telemetry_heartbeat", service="api")
        self.monitor.tick(89)
        self.assertFalse(self.events)
        for t in (90, 95):
            self.monitor.tick(t)
        for t in (100, 130):
            self.record(t, "telemetry_heartbeat", service="api")
        self.assertEqual(self.rules(), [("heartbeat", "alert"), ("heartbeat", "recovered")])

    def test_backlog(self):
        for t in (0, 15, 60):
            self.record(t, "queue_stats", queues=[
                dict(Kind="wish_review", Due=3, Oldest=301, Attention=1)])
        for t in (75, 90):
            self.record(t, "queue_stats", queues=[])
        for rule in ("wait", "urgent", "attention", "stall"):
            self.assertEqual([s for k, s in self.rules() if k == rule], ["alert", "recovered"])

    def test_progress_and_collection(self):
        for t in (1, 16):
            self.record(t, "queue_error")
        self.monitor.tick(51)
        self.record(55, "queue_stats", queues=[dict(Kind="box_screen", Due=1, Attention=0, Oldest=0)])
        self.record(100, "scan_result", scanner="box", failed=False, result="applied")
        self.record(115, "queue_stats", queues=[dict(Kind="box_screen", Due=1, Attention=0, Oldest=0)])
        self.assertEqual(self.rules(), [("sample", "alert"), ("collector", "alert"),
                                        ("collector", "recovered"), ("sample", "recovered")])

    def test_invalid_samples(self):
        for at in (1, 16):
            self.record(at, "pool_error", service="api")
            self.record(at, "queue_stats", queues=[dict(Kind=None)])
        for at in (31, 46):
            self.record(at, "process_stats", service="api")
            self.record(at, "queue_stats", queues=None)
        self.assertEqual(self.rules(), [("pool", "alert"), ("sample", "alert"),
                                        ("pool", "recovered"), ("sample", "recovered")])

    def test_care_and_deletion_progress(self):
        samples = [dict(Kind=k, Due=1, Attention=0, Oldest=0) for k in (
            "delete_account_attention", "delete_evidence_cleaning",
            "content_care", "whisper_care")]
        self.record(1, "queue_stats", queues=samples)
        self.record(59, "scan_result", scanner="delete_evidence", result="applied", failed=False)
        for target in ("content_care", "whisper_care"):
            self.record(60, "care_result", scanner=target, result="success",
                        advanced=target == "whisper_care")
        self.record(61, "queue_stats", queues=samples)
        self.assertEqual([(v["rule"], v["target"]) for v in self.events], [
            ("attention", "delete_account"), ("stall", "content_care"),
            ("stall", "delete_account")])
        for at in (76, 91):
            self.record(at, "queue_stats", queues=[])
        self.assertEqual([s for _, s in self.rules()], ["alert"] * 3 + ["recovered"] * 3)

    def test_manifest_and_failed_scan(self):
        self.record(0, "manifest_error")
        self.record(1, "manifest_stats", count=0)
        self.record(2, "manifest_stats", count=0, bytes=0)
        self.record(3, "manifest_stats", count=0, bytes=0)
        self.assertEqual(self.rules(), [("manifest", "alert"), ("manifest", "recovered")])
        self.record(4, "scan_result", scanner="box", result="applied", failed=True)
        self.assertNotIn("box_screen", self.monitor.progress)

    def test_missing_wait_cannot_clear_alarm(self):
        row = dict(Kind="wish_review", Due=2, Attention=0, Oldest=310)
        for at in (0, 15):
            self.record(at, "queue_stats", queues=[row])
        del row["Oldest"]
        for at in (30, 45):
            self.record(at, "queue_stats", queues=[row])
        self.assertIn(("sample", "alert"), self.rules())
        self.assertNotIn(("wait", "recovered"), self.rules())
        self.assertNotIn(("urgent", "recovered"), self.rules())

    def test_incomplete_recovery(self):
        self.record(0, "queue_stats", queues=[dict(Kind="wish_review", Due=1, Attention=0, Oldest=305)])
        self.record(15, "queue_stats", queues=[])
        self.record(30, "queue_error")
        self.record(45, "queue_stats", queues=[])
        self.assertNotIn(("urgent", "recovered"), self.rules())
        self.record(60, "queue_stats", queues=[])
        self.assertIn(("urgent", "recovered"), self.rules())

    def test_forecast_gap(self):
        for day in range(8):
            self.record(day * 86400, "process_stats", service="account", journal_bytes=day * (2 << 20))
        for at in (0, 30):
            self.record(10 * 86400 + at, "process_stats", service="account", journal_bytes=14 << 20)
        self.assertNotIn(("journal_warn", "recovered"), self.rules())
        for day in range(11, 19):
            self.record(day * 86400, "process_stats", service="account", journal_bytes=14 << 20)
        self.assertIn(("journal_warn", "recovered"), self.rules())

    def test_journal(self):
        for day in range(8):
            self.record(day * 86400, "process_stats", service="account", journal_bytes=day * (2 << 20))
        self.assertEqual(self.rules(), [("journal_warn", "alert"), ("journal_high", "alert")])
        self.record(7 * 86400 + 30, "process_stats", service="account", journal_bytes=31 << 20)
        for at in (60, 90):
            self.record(7 * 86400 + at, "process_stats", service="account", journal_bytes=-1)
        self.record(7 * 86400 + 120, "journal_access", write=True, result="failure")
        self.assertEqual(self.rules()[-3:], [("journal_full", "alert"),
                                             ("journal_missing", "alert"),
                                             ("journal_write", "alert")])

    def test_bounded_windows(self):
        route = "/api/v1/wishes"
        for i in range(10000):
            self.record(1, "http_request_completed", path=route, method="GET",
                        duration_us=100001 if i < 500 else 99999, status=200)
        for value in (None, -1, True, "bad", float("nan")):
            self.record(1, "http_request_completed", path=route, method="GET",
                        duration_us=value, status=200)
        self.assertEqual(list(self.monitor.requests[route]), [[1, 10000, 500]])
        self.monitor.tick(60)
        self.monitor.tick(120)
        self.assertEqual(self.rules(), [])
        self.monitor.tick(301)
        self.assertFalse(self.monitor.requests[route])

    def test_windows(self):
        for i in range(100):
            self.record(1, "http_request_completed", path="/api/v1/wishes", method="GET",
                        duration_us=1, status=500 if i < 6 else 200)
        for t in (60, 120, 180):
            self.monitor.tick(t)
        self.assertEqual(self.rules(), [("p95", "alert")])
        for _ in range(100):
            self.record(301, "http_request_completed", path="/api/v1/wishes", method="GET",
                        duration_us=100000, status=200)
        self.monitor.tick(302)
        self.monitor.tick(362)
        self.assertEqual(self.rules()[-1], ("p95", "recovered"))

    def test_failures(self):
        for t in range(4):
            self.record(t, "scan_result", scanner="box", failed=t < 2,
                        result="invalid" if t < 2 else "missing")
            self.record(t, "recovery_gate", scope="account", failed=t < 2)
        for rule in ("scan_invalid", "scan_failure", "recovery_gate"):
            self.assertEqual([s for k, s in self.rules() if k == rule], ["alert", "recovered"])

    def test_scan_summary(self):
        for at, result in enumerate(("applied", "replayed", "deferred", "private-marker")):
            self.record(at, "scan_result", scanner="content", failed=False,
                        result=result, duration=.125)
        self.monitor.tick(30)
        summary = self.events[-1]
        self.assertEqual(summary["state"], "summary")
        self.assertEqual(summary["counts"], {"calls": 4, "duration_us": 500000,
                                              "applied": 1, "replayed": 1,
                                              "deferred": 1, "invalid": 1})
        self.assertNotIn("private-marker", str(self.events))
        self.assertEqual(summary["last_progress_seconds"], 30)
