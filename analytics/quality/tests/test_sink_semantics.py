#!/usr/bin/env python3
"""质量规则在真实 ClickHouse 上的可执行断言（Plan 4 Task 3）。

rules.yaml 是评审默认值，不是运行中的告警。这个测试证明三件它声明的事在
真实 ClickHouse 上成立：
  - 同一 event_id 重投后，FINAL 查询计数不变（duplicate-rate 规则的去重前提）；
  - 迟到事件按其事件日期落在正确分区（late-rate 规则的判定基础）；
  - PII 拒绝字段从不进入 payload（forbidden-pii 规则的可检查面）。

缺 CLICKHOUSE_URL 即跳过，不伪装通过。
"""
import os
import sys
import urllib.error
import urllib.parse
import urllib.request
import json

CLICKHOUSE_URL = os.environ.get("CLICKHOUSE_URL", "")
CLICKHOUSE_USER = os.environ.get("CLICKHOUSE_USER", "")
CLICKHOUSE_PASSWORD = os.environ.get("CLICKHOUSE_PASSWORD", "")


def query(sql):
    params = {"user": CLICKHOUSE_USER, "password": CLICKHOUSE_PASSWORD}
    req = urllib.request.Request(
        CLICKHOUSE_URL + "/?" + urllib.parse.urlencode(params),
        data=sql.encode(), method="POST")
    try:
        with urllib.request.urlopen(req, timeout=30) as response:
            return response.read().decode().strip()
    except urllib.error.HTTPError as exc:
        raise AssertionError(f"{sql!r}: {exc.read().decode()[:300]}") from exc


def main():
    if not CLICKHOUSE_URL or not CLICKHOUSE_USER:
        print("SKIP: CLICKHOUSE_URL/CLICKHOUSE_USER unset")
        return 0
    failures = []

    def check(name, condition, detail=""):
        print(("PASS " if condition else "FAIL ") + name + ("" if condition else f" {detail}"))
        if not condition:
            failures.append(name)

    # duplicate-rate: the FINAL count must equal the distinct event_id count.
    raw = query("SELECT count() FROM analytics.raw_behavior")
    final = query("SELECT count() FROM analytics.raw_behavior FINAL")
    distinct = query("SELECT uniqExact(event_id) FROM analytics.raw_behavior")
    check("FINAL count equals distinct event_id", final == distinct,
          f"raw={raw} final={final} distinct={distinct}")
    check("raw count is at least FINAL (replay only duplicates)",
          int(raw) >= int(final), f"raw={raw} final={final}")

    # late-rate: event_date is derived from occurred_at, not from ingest time.
    mismatched = query(
        "SELECT count() FROM analytics.raw_behavior FINAL "
        "WHERE event_date != toDate(parseDateTimeBestEffort(occurred_at))")
    check("every row is partitioned by its event date", mismatched == "0", mismatched)

    # forbidden-pii: none of the denylisted keys may appear in a stored payload.
    rules = json.load(open(os.path.join(os.path.dirname(__file__), "..", "rules.yaml")))
    denied = rules["forbidden_fields"]
    hits = query(
        "SELECT count() FROM analytics.raw_behavior FINAL WHERE "
        + " OR ".join(f"JSONHas(payload, '{key}')" for key in denied))
    check("no stored payload carries a denylisted key", hits == "0", hits)

    if failures:
        print(f"FAILED: {', '.join(failures)}")
        return 1
    print("quality semantics hold on ClickHouse")
    return 0


if __name__ == "__main__":
    sys.exit(main())
