#!/usr/bin/env python3
"""Task4b launcher unit tests: pure parsing/manifest logic, no Docker/MQ.

Runs with `python3 scripts/test_r4_verify_order_worker.py`. It imports the
launcher module's helpers by exec'ing only the function definitions, so no
private resources are touched.
"""
import importlib.util, pathlib, re, sys, unittest

ROOT = pathlib.Path(__file__).resolve().parent.parent
LAUNCHER = ROOT / 'scripts' / 'r4_verify_order_worker.py'


def load_helpers():
    # Extract only the pure helper function bodies (they do not call Private()).
    src = LAUNCHER.read_text()
    start = src.index('def group_present(')
    end = src.index('evidence_path=WORK/')
    namespace = {'re': re, 'pathlib': pathlib}
    exec(compile(src[start:end], str(LAUNCHER), 'exec'), namespace)
    return namespace


class ParseTests(unittest.TestCase):
    def setUp(self):
        self.h = load_helpers()

    def test_group_present_uses_config_not_per_topic_rows(self):
        calls = []

        def fake(*args):
            calls.append(args)
            if args[0] == 'getConsumerConfig':
                return ''
            if args[0] == 'consumerProgress':
                # Global listing: no line starts with this group.
                return '#Group  #Count\nother_group 0\n'
            if args[0] == 'consumerConnection':
                return 'No route info'
            return ''

        self.h['admin_capture'] = fake
        present, why = self.h['group_present']('mall_order_worker_verify_' + 'a' * 32)
        self.assertFalse(present, why)
        self.assertEqual(calls[0][0], 'getConsumerConfig')

    def test_group_present_detects_config(self):
        self.h['admin_capture'] = lambda *a: 'groupName = mall_order_worker_verify_x' if a[0] == 'getConsumerConfig' else ''
        present, why = self.h['group_present']('mall_order_worker_verify_x')
        self.assertTrue(present)
        self.assertIn('config', why)

    def test_group_present_detects_global_progress(self):
        group = 'mall_order_worker_verify_' + 'b' * 32
        def fake(*a):
            if a[0] == 'getConsumerConfig':
                return ''
            if a[0] == 'consumerProgress':
                return group + '_mall_order_work_v1  0  OFFLINE  0  0\n'
            return ''
        self.h['admin_capture'] = fake
        present, why = self.h['group_present'](group)
        self.assertTrue(present)
        self.assertIn('progress', why)

    def test_group_offsets_parses_per_topic_queue(self):
        def fake(*a):
            if a[0] != 'consumerProgress':
                return ''
            topic = a[a.index('-t') + 1]
            return ('#Topic #Broker Name #QID #Broker Offset #Consumer Offset\n'
                    f'{topic} rmq-broker 0 7 5\n')
        self.h['admin_capture'] = fake
        rows = self.h['group_offsets']('g')
        self.assertEqual(set(rows), {'mall_order_work_v1/0', 'mall_order_deadlines_v1/0'})
        self.assertEqual(rows['mall_order_work_v1/0']['broker_offset'], 7)
        self.assertEqual(rows['mall_order_work_v1/0']['consumer_offset'], 5)
        self.assertEqual(rows['mall_order_work_v1/0']['queue'], 0)


class ManifestTests(unittest.TestCase):
    """Pin the corrected outbox/ack semantics (I1): status 1 pending, not 0."""

    def test_pending_status_is_one(self):
        src = (ROOT / 'services/mall-order/message_outbox.go').read_text()
        self.assertRegex(src, r'messagePending\s+int8\s*=\s*1\b')
        self.assertRegex(src, r'messageDelivered\s+int8\s*=\s*2\b')
        self.assertRegex(src, r'messageFailed\s+int8\s*=\s*3\b')

    def test_launcher_never_queries_status_zero(self):
        src = LAUNCHER.read_text()
        self.assertNotIn('status=0', src, 'outbox pending is 1, not 0')
        self.assertIn('outbox_pending', src)
        self.assertIn('future_pending', src)
        self.assertIn('visible_ack', src)

    def test_drain_helper_never_queries_status_zero(self):
        helper = ROOT / '.superpowers/sdd/2026-11-29-商城RocketMQ与秒杀到期改价/task4b-drain-manifest.py'
        self.assertNotIn('status=0', helper.read_text(), 'outbox pending is 1, not 0')


class AckIndexTests(unittest.TestCase):
    """Pin N1: visible_ack comes from real process logs, never test prose."""

    RUN = 'a' * 32
    SCHEMA = 'market_rmq_worker_' + 'a' * 32
    GROUP = 'mall_order_worker_verify_' + 'a' * 32
    # A fixed UTC window: 2026-11-30T07:00:00Z .. 08:00:00Z in epoch ms.
    START = 1796022000000
    END = 1796025600000

    def setUp(self):
        import tempfile
        self.h = load_helpers()
        self.tmp = pathlib.Path(tempfile.mkdtemp())
        self.work = self.tmp
        self.log = self.tmp / ('task-42-process-' + self.RUN + '-worker-123.log')
        self.idx = self.tmp / 'index.json'
        self.STARTED = self.START + 60_000
        self.CREATED = self.END - 60_000

    def _verify(self, body):
        import json
        self.idx.write_text(json.dumps(body))
        return self.h['verify_ack_index'](str(self.idx), str(self.work), self.RUN, self.SCHEMA, self.GROUP, self.START, self.END)

    def _touch_in_window(self, p, ms=None):
        import os
        t = (ms if ms is not None else (self.START + 120_000)) / 1000
        os.utime(p, (t, t))

    def _body(self, entries, run=None, started=None, created=None):
        return {'run_id': run or self.RUN, 'schema': self.SCHEMA, 'group': self.GROUP,
                'started_ms': self.STARTED if started is None else started,
                'created_ms': self.CREATED if created is None else created, 'entries': entries}

    def _entry(self, start=0, kind='fulfillment', id=1, gen=0, event='order.fulfillment:1:0', log=None):
        return {'stage': 'test', 'log_path': str(log or self.log), 'start_byte': start,
                'kind': kind, 'id': id, 'generation': gen, 'event_id': event}

    def _ack_line(self, id=1, gen=0, event='order.fulfillment:1:0', broker='BID1', ts='2026/11/30 07:30:00'):
        return f'{ts} order task ack_confirmed kind=fulfillment id={id} generation={gen} brokerMessageID={broker} eventID={event}\n'

    def test_exact_in_window_proven(self):
        self.log.write_text(self._ack_line()); self._touch_in_window(self.log)
        r = self._verify(self._body([self._entry()]))
        self.assertTrue(r['proven'], r)

    def test_test_prose_only_is_unknown(self):
        self.log.write_text('    task_worker_real_test.go:369: PROOF ... exact ack_confirmed evidence\n'); self._touch_in_window(self.log)
        r = self._verify(self._body([self._entry()]))
        self.assertFalse(r['proven'], r)
        self.assertIn('no strict', r['reason'])

    def test_ack_before_offset_is_unknown(self):
        self.log.write_text(self._ack_line()); self._touch_in_window(self.log)
        r = self._verify(self._body([self._entry(start=10_000)]))
        self.assertFalse(r['proven'], r)

    def test_wrong_index_run_is_unknown(self):
        self.log.write_text(self._ack_line()); self._touch_in_window(self.log)
        r = self._verify(self._body([self._entry()], run='b' * 32))
        self.assertFalse(r['proven'], r)

    def test_wrong_id_or_gen_is_unknown(self):
        self.log.write_text(self._ack_line()); self._touch_in_window(self.log)
        self.assertFalse(self._verify(self._body([self._entry(id=2)]))['proven'])
        self.assertFalse(self._verify(self._body([self._entry(gen=5)]))['proven'])

    def test_missing_log_file_is_unknown(self):
        r = self._verify(self._body([self._entry(log=self.tmp / 'nope.log')]))
        self.assertFalse(r['proven'], r)

    def test_log_outside_owned_workspace_is_unknown(self):
        other = pathlib.Path('/tmp/not-owned-task-42-process-x.log')
        other.write_text(self._ack_line())
        try:
            r = self._verify(self._body([self._entry(log=other)]))
            self.assertFalse(r['proven'], r)
        finally:
            other.unlink(missing_ok=True)

    def test_empty_broker_id_is_unknown(self):
        self.log.write_text(self._ack_line(broker='')); self._touch_in_window(self.log)
        self.assertFalse(self._verify(self._body([self._entry()]))['proven'])

    # ---- run-binding (New-I1) RED cases ----

    def test_prior_run_same_id_gen_is_unknown(self):
        # A real log from a PRIOR run with the identical id/gen/eventID must not
        # prove this run. Its filename carries a different 32-hex run ID.
        prior = self.tmp / ('task-42-process-' + 'b' * 32 + '-worker-999.log')
        prior.write_text(self._ack_line())
        self._touch_in_window(prior)  # mtime inside window; rejection must be filename/run
        r = self._verify(self._body([self._entry(log=prior)]))
        self.assertFalse(r['proven'], r)

    def test_old_filename_touched_now_is_unknown(self):
        # Touching an OLD-run filename so its mtime is now must not prove it.
        prior = self.tmp / ('task-42-process-' + 'b' * 32 + '-worker-999.log')
        prior.write_text(self._ack_line())
        self._touch_in_window(prior)  # touched to window but wrong-run filename
        r = self._verify(self._body([self._entry(log=prior)]))
        self.assertFalse(r['proven'], r)

    def test_generic_prefix_filename_is_unknown(self):
        generic = self.tmp / 'task-42-process-worker-123.log'
        generic.write_text(self._ack_line()); self._touch_in_window(generic)
        r = self._verify(self._body([self._entry(log=generic)]))
        self.assertFalse(r['proven'], r)

    def test_missing_started_is_unknown(self):
        self.log.write_text(self._ack_line()); self._touch_in_window(self.log)
        body = self._body([self._entry()]); del body['started_ms']
        self.assertFalse(self._verify(body)['proven'])

    def test_started_outside_window_is_unknown(self):
        self.log.write_text(self._ack_line()); self._touch_in_window(self.log)
        self.assertFalse(self._verify(self._body([self._entry()], started=self.END + 3600_000))['proven'])

    def test_future_created_is_unknown(self):
        self.log.write_text(self._ack_line()); self._touch_in_window(self.log)
        self.assertFalse(self._verify(self._body([self._entry()], created=self.END + 3600_000))['proven'])

    def test_old_ack_timestamp_is_unknown(self):
        # ACK line timestamp from an earlier day, even with matching identity.
        self.log.write_text(self._ack_line(ts='2026/11/29 07:30:00')); self._touch_in_window(self.log)
        r = self._verify(self._body([self._entry()]))
        self.assertFalse(r['proven'], r)
        self.assertIn('timestamp outside', r['reason'])

    def test_second_precision_rounding_within_1s_ok(self):
        # ACK at the exact start second (second precision) is accepted.
        import datetime
        sec = datetime.datetime.fromtimestamp(self.START / 1000, datetime.timezone.utc).strftime('%Y/%m/%d %H:%M:%S')
        self.log.write_text(self._ack_line(ts=sec)); self._touch_in_window(self.log)
        self.assertTrue(self._verify(self._body([self._entry()]))['proven'])

    def test_launcher_does_not_use_gotest_log_for_ack(self):
        src = LAUNCHER.read_text()
        self.assertNotIn("'ack_confirmed' in b", src, 'ACK must not be derived from test jsonlog substrings')
        self.assertIn('verify_ack_index', src)
        self.assertIn('probe_start_ms', src)
        self.assertIn('RUNLOG_NAME', src)


if __name__ == '__main__':
    unittest.main(verbosity=2)
