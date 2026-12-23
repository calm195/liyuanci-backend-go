"""读取同一环境的实时 Zap 行，向标准输出发送本地告警、恢复与扫描汇总。"""
from collections import Counter, defaultdict, deque
import json
import math
import queue
import sys
import threading
import time


ROUTES = {"/api/v1/" + suffix for suffix in (
    "wishes", "stories", "me/wishes", "me/applications", "whispers/posts"
)}
CLEANUP = ("delete_account", "delete_evidence")
CARE = ("content_care", "whisper_care")
SCANNERS = {
    **{name: name for name in CLEANUP + CARE},
    "content": "wish_review", "review": "wish_review",
    "box": "box_screen", "notice": "box_notice",
    "card": "student_card.scan", "pair": "matchmaking_auto_pairing",
    "whispers": "whisper_review", "capsule": "whisper_capsule_unlock",
}
POOLS = {"api", "host", "whisper_api", "development", "content",
         "card", "whispers", "account", "evidence"}
SERVICES = {"api"} | {"business-" + name for name in
                      ("content", "card", "whispers", "account", "evidence")}


class Monitor:
    """按事件到达的单调时间采样。未知标签不进入输出，缺测不计为恢复。"""

    def __init__(self, emit, start):
        self.emit = emit
        self.active = set()
        self.streak = defaultdict(int)
        self.heartbeats = {}
        self.requests = defaultdict(deque)
        self.last_window = start
        self.last_summary = start
        self.scans = defaultdict(Counter)
        self.last_sample = None
        self.progress = {}
        self.backlog = {}
        self.journal_days = deque(maxlen=8)
        self.forecast_alerts = set()

    def check(self, rule, name, bad, required=1):
        key = rule, name
        if bad == (key in self.active):
            self.streak[key] = 0
            return
        self.streak[key] += 1
        if self.streak[key] >= (required if bad else 2):
            self.streak[key] = 0
            if bad:
                self.active.add(key)
            else:
                self.active.remove(key)
            self.emit({"state": "alert" if bad else "recovered",
                       "rule": rule, "target": name})

    def interrupt_samples(self, rules):
        # 恢复需要连续两次有效样本。采集失败或中断时保留告警，清除尚未连续达标的次数。
        for key in self.streak:
            if key[0] in rules:
                self.streak[key] = 0

    def journal(self, row, now):
        size = row.get("journal_bytes", -1)
        invalid = type(size) is not int or size < 0 or row.get("journal_state", "present") != "present"
        self.check("journal_missing", "account", invalid, 2)
        if invalid:
            self.interrupt_samples(("journal_warn", "journal_high", "journal_full"))
            return
        limit = 32 << 20
        # 单个实时采集进程按单调时间取日样本。缺日或重启后重新积累。
        history = self.journal_days
        if history and now - history[-1][0] > 86400 + 300:
            history.clear()
        if not history or now - history[-1][0] >= 86400:
            history.append((now, size))
        days = None
        if len(history) == 8:
            growth = history[-1][1] - history[0][1]
            if growth > 0:
                days = 7 * (limit - size) / growth
        for rule, ratio, horizon in (("journal_warn", .6, 30), ("journal_high", .8, 14)):
            predicted = days is not None and days <= horizon
            if predicted:
                self.forecast_alerts.add(rule)
            # 过去由增长速度触发的告警，须等完整的七日趋势恢复才可解除。
            if rule in self.forecast_alerts and len(history) < 8:
                self.streak[rule, "account"] = 0
                continue
            self.check(rule, "account", size >= ratio * limit or predicted)
            if (rule, "account") not in self.active:
                self.forecast_alerts.discard(rule)
        self.check("journal_full", "account", size >= .9 * limit)

    def tick(self, now):
        for name, last in self.heartbeats.items():
            if now - last >= 90:
                self.check("heartbeat", name, True)
        if self.last_sample is not None and now - self.last_sample >= 35:
            self.check("collector", "content", True)
            self.interrupt_samples(("attention", "wait", "urgent", "stall", "sample"))
        if now - self.last_summary >= 30:
            for name, counts in self.scans.items():
                last = self.progress.get(name)
                self.emit({"state": "summary", "target": name, "counts": dict(counts),
                           "window_seconds": round(now - self.last_summary),
                           "last_progress_seconds": None if last is None else round(now - last)})
            self.scans.clear()
            self.last_summary = now
        # 按秒累计近五分钟总量与超限量。最近秩 P95 超限等价于超限数严格大于 5%。
        # 失败请求计入超限，无须常驻所有请求或每分钟排序。
        if now - self.last_window < 60:
            return
        self.last_window = now
        for route, samples in self.requests.items():
            while samples and int(now) - samples[0][0] >= 300:
                samples.popleft()
            total = sum(bucket[1] for bucket in samples)
            if total >= 100:
                slow = sum(bucket[2] for bucket in samples)
                self.check("p95", route, slow * 20 > total, 2)
            else:
                self.streak["p95", route] = 0

    def record(self, row, now):
        event = row.get("event")
        name = row.get("service")
        if event == "care_result" and row.get("scanner") in CARE:
            failed = row["result"] != "success"
            result = "failure" if failed else "applied" if row["advanced"] else "empty"
            row = dict(row, result=result, failed=failed)
            event = "scan_result"
        if event == "telemetry_heartbeat" and name in SERVICES:
            self.heartbeats[name] = now
            self.check("heartbeat", name, False)
        elif event in ("pool_error", "process_stats") and name in POOLS:
            self.check("pool", name, event == "pool_error", 2)
            if name == "account":
                self.journal(row, now)
        elif event in ("manifest_stats", "manifest_error"):
            valid = event == "manifest_stats" and all(
                type(row.get(field)) is int and row[field] >= 0 for field in ("count", "bytes"))
            self.check("manifest", "account", not valid)
        elif event == "journal_access" and row.get("write") is True:
            self.check("journal_write", "privacy", row.get("result") != "success")
        elif event in ("queue_stats", "queue_error"):
            samples = row.get("queues")
            if event == "queue_stats" and ("queues" not in row or not valid_queues(samples)):
                event = "queue_error"
            self.last_sample = now
            self.check("collector", "content", False)
            self.check("sample", "content", event == "queue_error", 2)
            if event == "queue_stats":
                self.queues(samples or [], now)
            else:
                self.interrupt_samples(("attention", "wait", "urgent", "stall"))
        elif event == "recovery_gate" and row.get("scope") in ("account", "evidence"):
            self.check("recovery_gate", row["scope"], row["failed"])
        elif event == "scan_result" and row.get("scanner") in SCANNERS:
            name = SCANNERS[row["scanner"]]
            outcome = row["result"]
            if outcome not in ("applied", "missing", "cancelled", "replayed", "deferred",
                               "stopped", "timeout", "failure", "empty", "invalid"):
                outcome = "invalid"
            counts = self.scans[name]
            counts["calls"] += 1
            counts[outcome] += 1
            elapsed = row.get("duration")
            if isinstance(elapsed, (float, int)) and math.isfinite(elapsed) and 0 <= elapsed < 86400:
                counts["duration_us"] += round(elapsed * 1000000)
            self.check("scan_failure", name, row["failed"], 2)
            self.check("scan_invalid", name, outcome == "invalid")
            if not row["failed"] and outcome in ("applied", "cancelled"):
                self.progress[name] = now
        elif event == "http_request_completed" and row.get("method") == "GET":
            route = row.get("path")
            if route in ROUTES:
                status = row.get("status")
                if type(status) is not int or not 100 <= status <= 599:
                    return
                value = row.get("duration_us") if 200 <= status < 300 else 100001
                if type(value) not in (float, int) or not 0 <= value < math.inf:
                    return
                samples = self.requests[route]
                second = int(now)
                if not samples or samples[-1][0] != second:
                    samples.append([second, 0, 0])
                samples[-1][1] += 1
                samples[-1][2] += value > 100000

    def queues(self, samples, now):
        rows = {item["Kind"]: item for item in samples}
        self.check("attention", "content", any(
            r["Attention"] for r in samples if not r["Kind"].startswith("delete_")))
        # 清理进程按职责推进，阶段只用于定位。attention 仍由原进程按到期时间领取。
        for scope in CLEANUP:
            stages = [rows.get(scope + "_" + stage, {}) for stage in
                      ("intent", "blocked", "cleaning", "verifying", "attention")]
            rows[scope] = {"Due": sum(s.get("Due", 0) for s in stages),
                           "Oldest": max(s.get("Oldest", 0) for s in stages)}
            self.check("attention", scope, scope + "_attention" in rows)
        for name in sorted(set(SCANNERS.values())):
            row = rows.get(name, {})
            if row.get("Due"):
                self.backlog.setdefault(name, now)
            else:
                self.backlog.pop(name, None)
            since = max(self.progress.get(name, 0), self.backlog.get(name, now))
            self.check("stall", name, now - since >= 60)
            oldest = row.get("Oldest", 0)
            self.check("wait", name, oldest > 60, 2)
            if name == "wish_review":
                self.check("urgent", name, oldest >= 300)


def valid_queues(samples):
    # Go 的空切片可能编码为 null。字段不完整的非空采样不能解除告警。
    if samples is None:
        return True
    if not isinstance(samples, list):
        return False
    seen = set()
    for item in samples:
        if not isinstance(item, dict):
            return False
        kind = item.get("Kind")
        if not isinstance(kind, str) or not kind or kind in seen:
            return False
        seen.add(kind)
        if not all(type(item.get(field)) is int and item[field] >= 0
                   for field in ("Due", "Attention")):
            return False
        oldest = item.get("Oldest")
        if type(oldest) not in (float, int) or not 0 <= oldest < math.inf:
            return False
    return True


def main():
    # 独立于输入行的时钟使日志源静默时仍会触发缺测告警。
    stream = queue.Queue(maxsize=4096)

    def read():
        for line in sys.stdin:
            stream.put(line)
        stream.put(None)

    threading.Thread(target=read, daemon=True).start()
    monitor = Monitor(lambda item: print(json.dumps(item), flush=True), time.monotonic())
    while True:
        monitor.tick(time.monotonic())
        try:
            line = stream.get(timeout=1)
        except queue.Empty:
            continue
        if line is None:
            return
        try:
            row = json.loads(line)
            if isinstance(row, dict):
                monitor.record(row, time.monotonic())
        except (ValueError, TypeError, KeyError, OverflowError):
            # 拒绝回显混入的日志行，避免泄露正文或凭据。
            continue


if __name__ == "__main__":
    main()
