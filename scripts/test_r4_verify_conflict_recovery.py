"""Offline only: no Private construction, Docker, SQL, Redis or auth calls."""
import contextlib
import io
import json
import pathlib
import subprocess
import unittest
from unittest.mock import Mock, patch

import r4_verify_conflict_recovery as recovery


class RecoveryTests(unittest.TestCase):
    def test_runtime_requires_explicit_controller_permission(self):
        with patch.object(recovery, 'run') as run, contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(SystemExit) as error:
                recovery.main([])
        self.assertEqual(error.exception.code, 2)
        run.assert_not_called()

    def test_unknown_arguments_do_not_enter_runtime(self):
        with patch.object(recovery, 'run') as run, contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(SystemExit):
                recovery.main(['--build'])
        run.assert_not_called()

    def test_permission_is_passed_but_errors_do_not_print_secrets(self):
        output = io.StringIO()
        with patch.object(recovery, 'run', side_effect=RuntimeError('token=DO_NOT_PRINT')) as run, patch.object(recovery.signal, 'signal'), contextlib.redirect_stdout(output):
            self.assertEqual(recovery.main(['--controller-ready']), 1)
        run.assert_called_once_with()
        self.assertNotIn('DO_NOT_PRINT', output.getvalue())

    def test_disconnect_bound_covers_actual_lock_wait_without_unbounded_probe(self):
        self.assertEqual(recovery.disconnect_budget(50), 90)
        self.assertEqual(recovery.disconnect_budget(120), 150)
        for invalid in (0, -1, True, '50', 121):
            with self.assertRaises(RuntimeError):
                recovery.disconnect_budget(invalid)

    def test_delta_alone_is_not_apply_evidence(self):
        winner, loser, tenant = 'winner', 'loser', 7
        state = {'stock': 2, 'buyer': {'7': loser}, 'pending': {}, 'restocked': [winner, loser]}
        self.assertTrue(recovery.applied_state(state, 2, winner, loser, tenant))
        for change in ({'stock': 3}, {'pending': {loser: 'snapshot'}},
                       {'buyer': {'7': winner}}, {'buyer': {}}, {'restocked': [winner]},
                       {'restocked': [winner, loser, 'unowned']}):
            self.assertFalse(recovery.applied_state(dict(state, **change), 2, winner, loser, tenant))

    def test_phase_deadline_never_fakes_success(self):
        with self.assertRaisesRegex(RuntimeError, 'phase deadline'):
            recovery.phase('missing', lambda: False, bool, timeout=0)
        self.assertTrue(recovery.phase('present', lambda: True, bool, timeout=0))

    def test_id_validation_prevents_interpolated_sql(self):
        for value in (0, -1, True, '1;DROP', 2**53):
            with self.assertRaises(RuntimeError):
                recovery.exact_id(value)
        self.assertEqual(recovery.exact_id(42), '42')
        with self.assertRaises(RuntimeError):
            recovery.voucher_id("M'; DELETE")

    def test_command_captures_diagnostics_and_limits_runtime(self):
        p = recovery.RecoveryPrivate.__new__(recovery.RecoveryPrivate)
        p.dc = ['owned-compose']
        result = subprocess.CompletedProcess([], 0, 'safe', 'SECRET')
        with patch.object(recovery.subprocess, 'run', return_value=result) as run, contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(p.command(['exec', 'owned']), (0, 'safe'))
            self.assertEqual(p.command(['logs', 'owned']), (0, 'safeSECRET'))
        self.assertEqual(out.getvalue(), '')
        self.assertEqual(run.call_args.kwargs['timeout'], 35)

    def test_empty_redis_lua_collections_normalize_safely(self):
        p = recovery.RecoveryPrivate.__new__(recovery.RecoveryPrivate)
        p.owned = Mock()
        p.redis = Mock(return_value=json.dumps({'stock': '2', 'buyer': ['7', 'v'], 'pending': {}, 'restocked': ['winner']}))
        self.assertEqual(p.redis_state(3), {'stock': 2, 'buyer': {'7': 'v'}, 'pending': {}, 'restocked': ['winner']})
        p.owned.assert_called_once_with(3)
        self.assertEqual(p.redis.call_args.args[0], 'EVAL')
        self.assertNotIn('SET', p.redis.call_args.args[1])

    def test_raw_mysql_keeps_embedded_pending_json(self):
        p = recovery.RecoveryPrivate.__new__(recovery.RecoveryPrivate)
        payload = {'pending_event': '{"voucher":"M20261127120000000001"}'}
        p.command = Mock(return_value=(0, '1\tM20261127120000000001\t3\t1\t0\t' + json.dumps(payload)))
        p.owned = Mock()
        self.assertEqual(p.outboxes(5)[0]['payload'], payload)
        self.assertIn('--raw', recovery.MYSQL[-1])

    def test_row_lock_requires_exact_row_before_handshake(self):
        p = Mock()
        p.dc = ['owned-compose']
        process = Mock()
        process.stdout = io.StringIO('CONNECTED:77\nLOCKED\n')
        process.stdin = io.StringIO()
        with patch.object(recovery.subprocess, 'Popen', return_value=process):
            lock = recovery.RowLock(p, 5, 9, 'M20261127120000000001')
            with self.assertRaisesRegex(RuntimeError, 'without exact pending row'):
                lock.acquire()
        sql = process.stdin.getvalue()
        self.assertIn('id=9 AND kind=3 AND status=1', sql)
        self.assertIn('FOR UPDATE', sql)
        self.assertNotIn('JOIN', sql)
        self.assertNotIn('SLEEP', sql)
        self.assertEqual(lock.connection, 77)  # Retained for error-path release.

    def test_row_lock_handshake_then_observable_blocked_update(self):
        p = Mock()
        p.dc = ['owned-compose']
        statement = 'UPDATE `seckill_outbox` SET `status`=2 WHERE id = 9 AND status = 1'
        p.sql.side_effect = ['1', '1\t172.20.0.9\t' + statement, '1', '0']
        process = Mock()
        process.stdout = io.StringIO('CONNECTED:77\n9\nLOCKED\n')
        process.stdin = io.StringIO()
        process.poll.return_value = None
        output = io.StringIO()
        with patch.object(recovery.subprocess, 'Popen', return_value=process), contextlib.redirect_stdout(output):
            lock = recovery.RowLock(p, 5, 9, 'M20261127120000000001', consumer_host='172.20.0.9')
            lock.acquire()
            self.assertTrue(lock.blocked())
            self.assertTrue(lock.disconnected())
        sql = p.sql.call_args_list[1].args[0]
        self.assertIn('performance_schema.data_lock_waits', sql)
        self.assertIn("l.LOCK_DATA='9'", sql)
        self.assertIn('t.PROCESSLIST_ID=77', sql)
        self.assertIn('UPDATE%seckill_outbox%', sql)
        self.assertEqual(lock.waiters, {1})
        self.assertIn('PROCESSLIST_ID IN (1)', p.sql.call_args.args[0])
        self.assertIn('holder=77 worker=1', output.getvalue())
        self.assertIn('owner=owned-consumer statement=MarkOutboxDone', output.getvalue())
        self.assertIn('OLD_SQL_GONE holder=77 workers=1', output.getvalue())
        self.assertIn('exact_lock_still_granted=true', output.getvalue())
        self.assertIn('SET SESSION wait_timeout=270', process.stdin.getvalue())
        self.assertNotIn('innodb_lock_wait_timeout=', process.stdin.getvalue())

    def test_blocked_statement_must_belong_to_owned_consumer_and_exact_guard(self):
        for host, statement in (('172.20.0.8', 'UPDATE `seckill_outbox` SET `status`=2 WHERE id = 9 AND status = 1'),
                                ('172.20.0.9', 'UPDATE secret_token'),
                                ('172.20.0.9', 'UPDATE `seckill_outbox` SET `status`=2 WHERE id = 8 AND status = 1')):
            p = Mock()
            p.sql.side_effect = ['1', '88\t' + host + '\t' + statement]
            lock = recovery.RowLock(p, 5, 9, 'M20261127120000000001', consumer_host='172.20.0.9')
            lock.process = Mock()
            lock.process.poll.return_value = None
            lock.connection = 77
            output = io.StringIO()
            with contextlib.redirect_stdout(output), self.assertRaises(RuntimeError):
                lock.blocked()
            self.assertEqual(lock.waiters, set())
            self.assertNotIn('secret_token', output.getvalue())
            self.assertEqual(p.sql.call_count, 2)

    def test_old_sql_must_disappear_with_holder_lock_still_granted(self):
        p = Mock()
        p.sql.side_effect = ['1', '1', '1', '0']
        lock = recovery.RowLock(p, 5, 9, 'M20261127120000000001')
        lock.process = Mock()
        lock.process.poll.return_value = None
        lock.connection = 77
        lock.waiters = {88}
        with contextlib.redirect_stdout(io.StringIO()) as output:
            self.assertFalse(lock.disconnected())
            self.assertTrue(lock.disconnected())
        self.assertEqual(output.getvalue().count('OLD_SQL_GONE'), 1)
        self.assertNotIn('KILL', ''.join(c.args[0] for c in p.sql.call_args_list))
        p.sql.side_effect = None
        p.sql.return_value = '0'
        with self.assertRaisesRegex(RuntimeError, 'no longer granted'):
            lock.disconnected()


    def test_release_failure_targets_only_exact_sql_lock(self):
        p = Mock()
        p.sql.side_effect = ['1', '', '0']
        lock = recovery.RowLock(p, 5, 9, 'M20261127120000000001')
        process = Mock()
        process.poll.return_value = None
        process.wait.side_effect = [subprocess.TimeoutExpired('owned', 8), 0]
        lock.process = process
        lock.connection = 77
        with self.assertRaisesRegex(RuntimeError, 'error-path release'):
            lock.close()
        process.kill.assert_called_once()
        queries = [call.args[0] for call in p.sql.call_args_list]
        self.assertEqual(queries[1], 'KILL CONNECTION 77')
        self.assertIn("l.LOCK_DATA='9'", queries[0])
        self.assertIn('t.PROCESSLIST_ID=77', queries[0])
        self.assertIn('ROLLBACK', process.stdin.write.call_args.args[0])

    def test_loser_cleanup_refuses_unfinished_or_unowned_intent(self):
        p = Mock()
        p.run = 'r4recovery-0123456789ab'
        p.sql.return_value = '0'
        with self.assertRaisesRegex(RuntimeError, 'refuse unfinished/unowned'):
            recovery.cleanup_loser(p, 5, 7, 'M20261127120000000001', 9)
        self.assertEqual(p.sql.call_count, 1)
        sql = p.sql.call_args.args[0]
        for guard in ('b.id=9', 'b.kind=3', 'b.status=2', 'a.owner=', 'a.run_id=', '$.activity_id', '$.tenant_id', '$.voucher'):
            self.assertIn(guard, sql)

    def test_consumer_labels_and_restart_policy_refuse_unowned_processes(self):
        labels = {'r4.verification.owner': recovery.OWNER,
                  'com.docker.compose.project': recovery.PROJECT,
                  'com.docker.compose.service': recovery.SERVICE,
                  'com.docker.compose.project.working_dir': str(recovery.ROOT / 'deploy/compose')}
        data = {'Config': {'Labels': labels}, 'HostConfig': {'RestartPolicy': {'Name': 'no'}}}
        recovery.RecoveryPrivate.validate_consumer(data)
        for key in labels:
            bad = dict(data, Config={'Labels': dict(labels, **{key: 'my-market'})})
            with self.assertRaises(RuntimeError):
                recovery.RecoveryPrivate.validate_consumer(bad)
        for policy in ('always', 'unless-stopped', 'on-failure'):
            bad = dict(data, HostConfig={'RestartPolicy': {'Name': policy}})
            with self.assertRaises(RuntimeError):
                recovery.RecoveryPrivate.validate_consumer(bad)

    def test_consumer_actions_refuse_changed_container_and_target_one_service(self):
        p = recovery.RecoveryPrivate.__new__(recovery.RecoveryPrivate)
        p.consumer_id = Mock(return_value=('owned', {}))
        p.command = Mock()
        with self.assertRaises(RuntimeError):
            p.consumer_action('kill', 'different')
        p.command.assert_not_called()
        p.consumer_action('kill', 'owned')
        p.command.assert_called_once_with(['kill', '-s', 'SIGKILL', recovery.SERVICE])
        with self.assertRaises(RuntimeError):
            p.consumer_action('build', 'owned')

    def test_source_has_no_build_business_mutation_or_bulk_delete(self):
        source = pathlib.Path(recovery.__file__).read_text()
        self.assertNotIn("['up'", source)
        self.assertNotIn("['build'", source)
        self.assertNotIn('FLUSHDB', source)
        self.assertNotIn('TRUNCATE', source)
        self.assertNotIn('SET sold_stock=', source)
        self.assertNotIn('time.sleep(', source)
        # The deliberate crash must be before lock release, then restart and done.
        start = source.index("phase('worker-mark-done-blocked'")
        crash = source.index("p.consumer_action('kill'", start)
        disconnect = source.index("phase('killed-worker-sql-disconnected'", crash)
        release = source.index('lock.close()', disconnect)
        pre_restart = source.index('PRE_RESTART intent=', release)
        restart = source.index("p.consumer_action('start'", pre_restart)
        done = source.index("phase('guarded-compensation-replay-done'", restart)
        self.assertLess(start, crash)
        self.assertLess(crash, disconnect)
        self.assertLess(disconnect, release)
        self.assertLess(release, pre_restart)
        self.assertLess(pre_restart, restart)
        self.assertLess(restart, done)
        self.assertIn('timeout=lock.disconnect_timeout', source)
        self.assertIn("not p.consumer_id()[1]['Running'] and p.outboxes(activity) == rows", source)
        self.assertNotIn('KILL CONNECTION {exact_id(worker)}', source)
        self.assertIn('if lock is not None:', source)
        self.assertIn("phase('error-path-consumer-restored'", source)
        self.assertIn('EVIDENCE_RETAINED', source)


if __name__ == '__main__':
    unittest.main()
