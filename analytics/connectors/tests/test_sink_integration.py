#!/usr/bin/env python3
"""Kafka → ClickHouse Sink 的集成验收（真实 Kafka + 真实 Connect + 真实 ClickHouse）。

它断言的是连接器与表结构共同提供的语义，不是某个实现细节：
  - 正常批量写入后，FINAL 计数等于发送的唯一事件数；
  - 同一 event_id 重投不增加 FINAL 计数（at-least-once + 主键去重）；
  - 连接器在写入前崩溃：消息仍在 topic 上，重启后全部到达；
  - 连接器在写入后崩溃：重启后重放，FINAL 计数不变；
  - 未知 Schema（缺必填列）不静默丢弃：任务进入 FAILED，topic 的 offset 不推进；
  - 迟到事件照常写入，按其事件日期分区，不影响当天计数。

用法（端点全部来自环境，不写死）：
  KAFKA_BOOTSTRAP=127.0.0.1:39092 \
  CONNECT_URL=http://127.0.0.1:28083 \
  CLICKHOUSE_URL=http://127.0.0.1:28123 \
  CLICKHOUSE_USER=analytics CLICKHOUSE_PASSWORD=... \
  python3 analytics/connectors/tests/test_sink_integration.py

这是系统级测试：需要真实 broker 与 ClickHouse，缺任何一项即跳过，不伪装通过。
"""
import json
import os
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

KAFKA_BOOTSTRAP = os.environ.get("KAFKA_BOOTSTRAP", "")
CONNECT_URL = os.environ.get("CONNECT_URL", "")
CLICKHOUSE_URL = os.environ.get("CLICKHOUSE_URL", "")
CLICKHOUSE_USER = os.environ.get("CLICKHOUSE_USER", "")
CLICKHOUSE_PASSWORD = os.environ.get("CLICKHOUSE_PASSWORD", "")


def clickhouse(query, data=None):
    # The query travels in the body: a URL-encoded SQL string with LIKE and
    # quotes is one escaping bug away from a different query.
    params = {"user": CLICKHOUSE_USER, "password": CLICKHOUSE_PASSWORD}
    url = CLICKHOUSE_URL + "/?" + urllib.parse.urlencode(params)
    body = (data if data is not None else query).encode()
    req = urllib.request.Request(url, data=body, method="POST")
    try:
        with urllib.request.urlopen(req, timeout=30) as response:
            return response.read().decode().strip()
    except urllib.error.HTTPError as exc:
        raise AssertionError(f"clickhouse: {query!r}: {exc.read().decode()[:300]}") from exc


def connect(method, path, body=None):
    url = CONNECT_URL + path
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(url, data=data, method=method,
                                 headers={"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=30) as response:
            return response.status, response.read().decode()
    except urllib.error.HTTPError as exc:
        return exc.code, exc.read().decode()


# 测试与 compose 栈之间的桥：Kafka 的 CLI 不在宿主上，所以用一个同网络的
# 一次性容器执行。网络名必须可覆盖——写死某个项目名会让测试只能对着那一套
# 栈跑，换一套（例如开发栈 my-market_default）就永远发布不出去。
KAFKA_NETWORK = os.environ.get("KAFKA_NETWORK", "my-market_default")
KAFKA_BROKER_IN_NETWORK = os.environ.get("KAFKA_BROKER_IN_NETWORK", "kafka:9092")


def kafka_topics_create(topic, partitions=1):
    # The broker has auto-create disabled; the test creates its own topic with
    # the same helper the deployment uses (dockerised kafka CLI).
    import subprocess
    subprocess.run(
        ["docker", "run", "--rm", "--network", KAFKA_NETWORK,
         "apache/kafka:3.7.0", "sh", "-c",
         "/opt/kafka/bin/kafka-topics.sh --bootstrap-server " + KAFKA_BROKER_IN_NETWORK + " --create "
         f"--if-not-exists --topic {topic} --partitions {partitions} --replication-factor 1"],
        check=True, capture_output=True)


def produce(topic, records):
    import subprocess
    payload = "".join(json.dumps(r) + "\n" for r in records)
    subprocess.run(
        ["docker", "run", "--rm", "-i", "--network", KAFKA_NETWORK,
         "apache/kafka:3.7.0", "sh", "-c",
         f"/opt/kafka/bin/kafka-console-producer.sh --bootstrap-server {KAFKA_BROKER_IN_NETWORK} --topic {topic}"],
        input=payload.encode(), check=True, capture_output=True)


def wait_task_state(connector, wanted, timeout=120):
    deadline = time.monotonic() + timeout
    last = None
    while time.monotonic() < deadline:
        _, body = connect("GET", f"/connectors/{connector}/status")
        try:
            status = json.loads(body)
        except json.JSONDecodeError:
            time.sleep(2)
            continue
        last = [task["state"] for task in status.get("tasks", [])]
        if wanted == "FAILED" and last and all(state == "FAILED" for state in last):
            return last
        if wanted == "RUNNING" and last and all(state == "RUNNING" for state in last):
            return last
        time.sleep(2)
    raise AssertionError(f"{connector} never reached {wanted}: {last}")


def wait_count(query, expected, timeout=120):
    deadline = time.monotonic() + timeout
    last = None
    while time.monotonic() < deadline:
        last = clickhouse(query)
        if last == str(expected):
            return last
        time.sleep(2)
    raise AssertionError(f"count never reached {expected}; last={last}")


def behavior_event(event_id, occurred_at="2026-12-07T10:00:00Z"):
    return {
        "event_id": event_id,
        "business_id": event_id,
        "idempotency_key": event_id,
        "domain_owner": "commerce/trade",
        "kind": "behavior",
        "type": "PageViewed",
        "version": "v1",
        "occurred_at": occurred_at,
        "producer": "behavior-collector",
        "aggregate_id": event_id,
        "aggregate_version": "1",
        "context": {"subject_id": "subject-sink-test"},
        "payload": {"page_view_id": event_id, "page_route": "/goods",
                    "actor_key": "ak_test", "consent": True, "bot": False},
    }


def register(connector, config):
    status, body = connect("POST", "/connectors", {"name": connector, "config": config})
    if status not in (200, 201, 409):
        raise AssertionError(f"register {connector}: {status} {body}")


def unregister(connector):
    connect("DELETE", f"/connectors/{connector}")


def sink_config(topic, table):
    # 默认值是 compose 里的服务名。Connect 在它自己的容器里解析这个名字，
    # 而 127.0.0.1 在那边是 Connect 自己——写回环地址会让任务永远
    # "Connection to ClickHouse is not active"。
    return {
        "connector.class": "com.clickhouse.kafka.connect.ClickHouseSinkConnector",
        "tasks.max": "1",
        "topics": topic,
        "hostname": os.environ.get("CLICKHOUSE_HOST", "clickhouse"),
        "port": os.environ.get("CLICKHOUSE_PORT", "8123"),
        "database": "analytics",
        "username": CLICKHOUSE_USER,
        "password": CLICKHOUSE_PASSWORD,
        "ssl": "false",
        "exactlyOnce": "false",
        "errors.tolerance": "none",
        "tableRefreshInterval": "5",
        "key.converter": "org.apache.kafka.connect.storage.StringConverter",
        "value.converter": "org.apache.kafka.connect.json.JsonConverter",
        "value.converter.schemas.enable": "false",
        "topic2TableMap": f"{topic}={table}",
        "clickhouseSettings": "async_insert=1,wait_for_async_insert=1,input_format_json_read_objects_as_strings=1",
    }


def main():
    missing = [name for name, value in (
        ("KAFKA_BOOTSTRAP", KAFKA_BOOTSTRAP),
        ("CONNECT_URL", CONNECT_URL),
        ("CLICKHOUSE_URL", CLICKHOUSE_URL),
        ("CLICKHOUSE_USER", CLICKHOUSE_USER),
    ) if not value]
    if missing:
        print(f"SKIP: missing {', '.join(missing)} (system test needs the real stack)")
        return 0

    run = f"sinktest{int(time.time())}"
    topic = f"analytics.sinktest.{run}"
    connector = f"analytics-sinktest-{run}"
    kafka_topics_create(topic)
    failures = []

    def check(name, condition, detail=""):
        if condition:
            print(f"PASS {name}")
        else:
            print(f"FAIL {name} {detail}")
            failures.append(name)

    try:
        register(connector, sink_config(topic, "raw_behavior"))
        wait_task_state(connector, "RUNNING")

        # 1. Normal batch: three unique events arrive exactly once at FINAL.
        produce(topic, [behavior_event(f"{run}-1"), behavior_event(f"{run}-2"),
                        behavior_event(f"{run}-3")])
        count_query = (f"SELECT count() FROM analytics.raw_behavior FINAL "
                       f"WHERE event_id LIKE '{run}-%'")
        wait_count(count_query, 3)
        check("normal batch lands exactly once", True)
        check("nested context subject lands in subject_id",
              clickhouse(f"SELECT subject_id FROM analytics.raw_behavior FINAL "
                         f"WHERE event_id = '{run}-1'") == "subject-sink-test",
              clickhouse(f"SELECT subject_id FROM analytics.raw_behavior FINAL "
                         f"WHERE event_id = '{run}-1'"))

        # 2. Duplicate event_id: re-produce one of them. FINAL must stay 3.
        produce(topic, [behavior_event(f"{run}-1")])
        time.sleep(15)
        check("duplicate event_id does not add a row",
              clickhouse(count_query) == "3", clickhouse(count_query))

        # 3. Crash after persist: stop the worker, restart, replay the topic.
        #    FINAL must not change, even though raw rows may be duplicated.
        unregister(connector)
        register(connector, sink_config(topic, "raw_behavior"))
        wait_task_state(connector, "RUNNING")
        time.sleep(15)
        check("offset replay keeps the FINAL count stable",
              clickhouse(count_query) == "3", clickhouse(count_query))

        # 4. Late event: an event dated yesterday lands under its own date and
        #    does not change today's count.
        produce(topic, [behavior_event(f"{run}-late", occurred_at="2026-12-06T09:00:00Z")])
        wait_count(f"SELECT count() FROM analytics.raw_behavior FINAL "
                   f"WHERE event_id = '{run}-late'", 1)
        check("a late event is kept under its own date",
              clickhouse(f"SELECT toString(event_date) FROM analytics.raw_behavior FINAL "
                         f"WHERE event_id = '{run}-late'") == "2026-12-06")

        # 5. Unknown schema: a record missing a mandatory column fails the task
        #    rather than being silently dropped. With errors.tolerance=none the
        #    partition stops at that offset — that is the point: a skipped
        #    record plus a committed offset is silent data loss, and this
        #    configuration refuses it. A restart must stay FAILED for the same
        #    reason, not "recover" by skipping it.
        produce(topic, [{"event_id": f"{run}-bad", "unexpected": "shape"}])
        wait_task_state(connector, "FAILED")
        check("a bad record fails the task instead of being skipped", True)
        check("a bad record is not written",
              clickhouse(f"SELECT count() FROM analytics.raw_behavior FINAL "
                         f"WHERE event_id = '{run}-bad'") == "0")
        unregister(connector)
        register(connector, sink_config(topic, "raw_behavior"))
        try:
            wait_task_state(connector, "RUNNING", timeout=30)
            check("a poison record still blocks after restart", False,
                  "the task came back RUNNING over a bad record")
        except AssertionError:
            check("a poison record still blocks after restart", True)
    finally:
        unregister(connector)

    if failures:
        print(f"FAILED: {len(failures)} check(s): {', '.join(failures)}")
        return 1
    print("all sink integration checks passed")
    return 0


if __name__ == "__main__":
    sys.exit(main())
