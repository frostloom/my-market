#!/usr/bin/env python3
"""Opt-in real conflict compensation/crash probe; private project ONLY.

No runtime work happens on import or without --controller-ready. No builds,
activity resets, global cleanup, artificial compensation apply, or SQL SLEEP.
"""
import argparse
import json
import queue
import re
import secrets
import signal
import subprocess
import threading
import time

from r4_verify_common import OWNER, PROJECT, ROOT, Private

SERVICE = 'mall-seckill-consumer'
MYSQL = ['exec', '-T', 'mysql', 'sh', '-c',
         'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot --default-character-set=utf8mb4 -N -B --raw --unbuffered market']


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def exact_id(value):
    require(type(value) is int and 0 < value <= 2**53 - 1, 'invalid exact owned id')
    return str(value)


def voucher_id(value):
    require(isinstance(value, str) and re.fullmatch(r'M[0-9]{20}', value), 'invalid voucher')
    return value


def phase(name, read, accept, timeout=90):
    """Bounded state observation, not a delay followed by a success assumption."""
    end = time.monotonic() + timeout
    wake = threading.Event()
    while True:
        state = read()
        if accept(state):
            print('PHASE=' + name + ' verified', flush=True)
            return state
        if time.monotonic() >= end:
            raise RuntimeError('phase deadline: ' + name)
        wake.wait(min(0.5, max(0, end - time.monotonic())))


def disconnect_budget(lock_wait_timeout):
    require(type(lock_wait_timeout) is int and 1 <= lock_wait_timeout <= 120,
            'SQL lock wait timeout exceeds bounded probe support')
    return max(90, lock_wait_timeout + 30)


def applied_state(state, stock, winner, loser, tenant):
    """An exact delta AND stable marker AND pending removal, never stock alone."""
    return (state['stock'] == stock and state['buyer'] == {str(tenant): loser}
            and state['pending'] == {} and set(state['restocked']) == {winner, loser})


class RecoveryPrivate(Private):
    def command(self, args, input=None, ok=(0,)):
        # Parent uses this even during ownership preflight. Never print stderr:
        # dependency/driver diagnostics may contain credentials. Output is parsed
        # by callers; only explicit non-secret phase evidence is printed.
        try:
            result = subprocess.run(self.dc + args, input=input, text=True,
                                    capture_output=True, timeout=35)
        except subprocess.TimeoutExpired:
            raise RuntimeError('bounded private command deadline') from None
        require(result.returncode in ok,
                'private operation failed exit=' + str(result.returncode))
        return result.returncode, result.stdout + (result.stderr if args[0] == 'logs' else '')

    def sql(self, query):
        # --raw preserves JSON's embedded original pending-event bytes. Batch
        # mysql without --raw escapes backslashes and breaks intent decoding.
        return self.command(MYSQL, query + ';\n')[1]

    def owned(self, activity):
        require(re.fullmatch(r'r4recovery-[0-9a-f]{12}', self.run), 'invalid run id')
        row = self.sql(f"SELECT owner,run_id FROM ai_gateway.r4_owned_activities WHERE activity_id={exact_id(activity)}").strip().split('\t')
        require(row == [OWNER, self.run], 'activity/run ownership mismatch')

    def ctl_checked(self, *args, expected=0):
        rc, out = self.command(['run', '--rm', '--no-deps', 'seckillctl'] + list(args), ok=(expected,))
        if rc:
            require(not out.strip(), 'refused CLI emitted success output')
            return None
        return json.loads(out)

    @staticmethod
    def validate_consumer(data):
        labels = data['Config']['Labels']
        require(labels.get('r4.verification.owner') == OWNER
                and labels.get('com.docker.compose.project') == PROJECT
                and labels.get('com.docker.compose.service') == SERVICE
                and labels.get('com.docker.compose.project.working_dir') == str(ROOT / 'deploy/compose'),
                'consumer ownership mismatch')
        require(data['HostConfig']['RestartPolicy']['Name'] in ('', 'no'),
                'consumer auto-restart would invalidate crash window')

    def consumer_id(self):
        _, out = self.command(['ps', '-aq', SERVICE])
        ids = out.split()
        require(len(ids) == 1, 'requires exactly one private consumer')
        data = json.loads(subprocess.check_output(['docker', 'inspect', ids[0]], text=True, timeout=10))[0]
        self.validate_consumer(data)
        return ids[0], data['State']

    def consumer_sql_host(self, identity):
        found, _ = self.consumer_id()
        require(found == identity, 'consumer changed before SQL ownership check')
        data = json.loads(subprocess.check_output(['docker', 'inspect', identity], text=True, timeout=10))[0]
        self.validate_consumer(data)
        addresses = {network['IPAddress'] for network in data['NetworkSettings']['Networks'].values() if network['IPAddress']}
        require(len(addresses) == 1, 'consumer SQL network ownership ambiguous')
        return addresses.pop()

    def consumer_action(self, action, identity):
        found, _ = self.consumer_id()
        require(found == identity, 'consumer container changed during probe')
        if action == 'kill':
            self.command(['kill', '-s', 'SIGKILL', SERVICE])
        elif action in ('stop', 'start'):
            self.command([action, SERVICE])
        else:
            raise RuntimeError('unsupported consumer action')

    def ready(self, identity):
        found, state = self.consumer_id()
        require(found == identity, 'consumer container identity changed')
        require(state['Status'] not in ('dead', 'removing'), 'consumer terminal failure')
        return state['Running'] and state.get('Health', {}).get('Status') == 'healthy'

    def redis_state(self, activity):
        self.owned(activity)
        # One read-only Lua call is an atomic Redis state observation. Sort hashes
        # client-side for stable equality; none of these values contain tokens.
        script = "return cjson.encode({stock=redis.call('GET',KEYS[1]),buyer=redis.call('HGETALL',KEYS[2]),pending=redis.call('HGETALL',KEYS[3]),restocked=redis.call('SMEMBERS',KEYS[4])})"
        raw = json.loads(self.redis('EVAL', script, '4', *[f'seckill:{k}:{activity}' for k in ('stock', 'buyer', 'pending', 'restocked')]))
        for key in ('buyer', 'pending', 'restocked'):
            if raw[key] == {}:  # Redis Lua cjson encodes empty tables as {}.
                raw[key] = []
            require(isinstance(raw[key], list), 'unexpected Redis collection shape')
        require(isinstance(raw['stock'], str) and raw['stock'].isdigit(), 'missing/corrupt owned stock')
        return {'stock': int(raw['stock']), 'buyer': dict(zip(raw['buyer'][::2], raw['buyer'][1::2])),
                'pending': dict(zip(raw['pending'][::2], raw['pending'][1::2])),
                'restocked': sorted(raw['restocked'])}

    def buyer_cas(self, activity, tenant, old, new):
        self.owned(activity)
        # Simulate ONLY lost/incorrect buyer ownership on this freshly owned
        # activity. Never add stock or rewrite a pending payload.
        script = "local cur=redis.call('HGET',KEYS[1],ARGV[1]); if (cur or '')~=ARGV[2] then return 0 end; if ARGV[3]=='' then redis.call('HDEL',KEYS[1],ARGV[1]) else redis.call('HSET',KEYS[1],ARGV[1],ARGV[3]) end; return 1"
        require(self.redis('EVAL', script, '1', f'seckill:buyer:{activity}', exact_id(tenant), old, new).strip() == '1',
                'owned buyer compare-and-set refused')

    def outboxes(self, activity):
        self.owned(activity)
        # Attribute by payload, NOT ticket join: the losing kind=3 has no ticket.
        out = self.sql(f"SELECT id,voucher_no,kind,status,retry_count,payload FROM market.seckill_outbox WHERE JSON_EXTRACT(payload,'$.activity_id')={activity} ORDER BY id")
        rows = []
        for line in out.splitlines():
            i, voucher, kind, status, retry, payload = line.split('\t', 5)
            rows.append({'id': int(i), 'voucher': voucher, 'kind': int(kind), 'status': int(status),
                         'retry': int(retry), 'payload': json.loads(payload)})
        return rows

    def winner(self, activity, tenant, voucher):
        self.owned(activity)
        # Full immutable event plus persisted ticket/authority identity and state.
        out = self.sql(f"SELECT s.voucher_no,s.activity_id,s.tenant_id,s.status,UNIX_TIMESTAMP(s.created_at)*1000,o.order_no,o.tenant_id,o.kind,o.status,o.closed_reason,b.status,b.payload FROM market.seckill_orders s JOIN market.mall_orders o ON o.order_no=s.voucher_no JOIN market.seckill_outbox b ON b.voucher_no=s.voucher_no AND b.kind=1 WHERE s.activity_id={activity} AND s.tenant_id={exact_id(tenant)} AND s.voucher_no='{voucher_id(voucher)}'")
        require(len(out.splitlines()) == 1, 'durable prior winner missing/ambiguous')
        fields = out.strip().split('\t', 11)
        event = json.loads(fields[11])
        require(event['voucher'] == voucher and event['activity_id'] == activity and event['tenant_id'] == tenant
                and int(float(fields[4])) == event['created_ms'], 'prior winner immutable snapshot mismatch')
        require(fields[3] == '5' and fields[6:11] == [str(tenant), '3', '5', '1', '2'],
                'prior winner not authority-expired with completed create intent')
        return fields


class RowLock:
    """Separate mysql session, exact row lock, output handshake, bounded release.

    mysql --unbuffered emits LOCKED only after SELECT FOR UPDATE completed.
    No SLEEP, SQL interpolation from unvalidated IDs, or host SQL endpoint.
    """
    def __init__(self, private, activity, intent, voucher, consumer_host=None, disconnect_timeout=90):
        private.owned(activity)
        self.p = private
        self.activity = int(exact_id(activity))
        self.intent = int(exact_id(intent))
        self.voucher = voucher_id(voucher)
        self.process = None
        self.connection = None
        self.waiters = set()
        self.consumer_host = consumer_host
        self.disconnect_timeout = disconnect_timeout
        self.holder_idle_timeout = disconnect_timeout + 180
        self.lines = queue.Queue()

    def acquire(self):
        self.process = subprocess.Popen(self.p.dc + MYSQL, stdin=subprocess.PIPE,
                                        stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True, bufsize=1)
        def drain():
            for line in self.process.stdout:
                self.lines.put(line.rstrip('\n'))
            self.lines.put(None)
        threading.Thread(target=drain, daemon=True).start()
        # Only the primary-key row is locked; marker validation is separate so a
        # JOIN FOR UPDATE cannot accidentally lock ownership or activity rows.
        sql = (f"SET SESSION wait_timeout={self.holder_idle_timeout}; "
               "SELECT CONCAT('CONNECTED:', CONNECTION_ID()); START TRANSACTION; "
               f"SELECT id FROM market.seckill_outbox WHERE id={self.intent} AND kind=3 AND status=1 AND voucher_no='{self.voucher}' "
               f"AND JSON_EXTRACT(payload,'$.activity_id')={self.activity} FOR UPDATE; "
               "SELECT 'LOCKED';\n")
        self.process.stdin.write(sql)
        self.process.stdin.flush()
        end = time.monotonic() + 12
        expected_row = False
        while time.monotonic() < end:
            try:
                line = self.lines.get(timeout=max(0.01, end - time.monotonic()))
            except queue.Empty:
                break
            if line is None:
                break
            if line.startswith('CONNECTED:'):
                self.connection = int(line.split(':')[1])
            if line == str(self.intent):
                expected_row = True
            if line == 'LOCKED':
                require(expected_row and self.connection is not None, 'lock handshake without exact pending row')
                print(f'PHASE=lock-acquired intent={self.intent} connection={self.connection}', flush=True)
                return
        raise RuntimeError('exact row lock handshake failed')

    def held(self):
        require(self.process.poll() is None and self.connection is not None, 'row lock session lost')
        q = ("SELECT COUNT(*) FROM performance_schema.data_locks l "
             "JOIN performance_schema.threads t ON t.THREAD_ID=l.THREAD_ID "
             f"WHERE t.PROCESSLIST_ID={self.connection} AND l.OBJECT_SCHEMA='market' AND l.OBJECT_NAME='seckill_outbox' "
             f"AND l.INDEX_NAME='PRIMARY' AND l.LOCK_DATA='{self.intent}' AND l.LOCK_STATUS='GRANTED' AND l.LOCK_MODE LIKE 'X%'")
        require(int(self.p.sql(q).strip()) > 0, 'exact holder lock no longer granted')

    def blocked(self):
        self.held()
        # Evidence that the NORMAL worker UPDATE is waiting on our exact PRIMARY
        # row and belongs to the exact inspected owned consumer network address.
        # Never print raw statement/driver text; match SQL exactly then log only
        # non-secret connection IDs and the known guarded MarkOutboxDone shape.
        q = ("SELECT r.PROCESSLIST_ID,r.PROCESSLIST_HOST,r.PROCESSLIST_INFO FROM performance_schema.data_lock_waits w "
             "JOIN performance_schema.data_locks l ON l.ENGINE_LOCK_ID=w.REQUESTING_ENGINE_LOCK_ID AND l.ENGINE=w.ENGINE "
             "JOIN performance_schema.threads t ON t.THREAD_ID=w.BLOCKING_THREAD_ID "
             "JOIN performance_schema.threads r ON r.THREAD_ID=w.REQUESTING_THREAD_ID "
             f"WHERE t.PROCESSLIST_ID={self.connection} AND l.OBJECT_SCHEMA='market' AND l.OBJECT_NAME='seckill_outbox' "
             f"AND l.INDEX_NAME='PRIMARY' AND l.LOCK_DATA='{self.intent}' AND r.PROCESSLIST_INFO LIKE 'UPDATE%seckill_outbox%'")
        current = set()
        for line in self.p.sql(q).splitlines():
            worker, host, statement = line.split('\t', 2)
            require(host.split(':', 1)[0] == self.consumer_host, 'blocked SQL not from owned consumer')
            require(re.fullmatch(r'UPDATE `seckill_outbox` SET `status`=2 WHERE id = ' + str(self.intent) + r' AND status = 1', statement),
                    'blocked statement is not exact guarded MarkOutboxDone')
            worker = int(exact_id(int(worker)))
            require(worker != self.connection, 'worker is lock holder')
            current.add(worker)
            if worker not in self.waiters:
                print(f'BLOCKED_UPDATE holder={self.connection} worker={worker} activity={self.activity} intent={self.intent} '
                      'owner=owned-consumer statement=MarkOutboxDone(status=2,id=exact,status=1)', flush=True)
        self.waiters.update(current)
        return bool(current)

    def disconnected(self):
        self.held()
        require(self.waiters, 'no observed worker SQL connection to verify')
        ids = ','.join(exact_id(i) for i in sorted(self.waiters))
        gone = self.p.sql(f'SELECT COUNT(*) FROM performance_schema.threads WHERE PROCESSLIST_ID IN ({ids})').strip() == '0'
        if gone:
            print(f'OLD_SQL_GONE holder={self.connection} workers={ids} intent={self.intent} exact_lock_still_granted=true', flush=True)
        return gone


    def close(self):
        if self.process is None:
            return
        failure = None
        try:
            if self.process.poll() is None:
                self.process.stdin.write('ROLLBACK;\n')
                self.process.stdin.flush()
                self.process.stdin.close()
                self.process.wait(timeout=8)
            require(self.process.returncode == 0, 'row lock session failed')
        except (OSError, subprocess.TimeoutExpired, RuntimeError) as error:
            failure = error
            self.process.kill()
            self.process.wait(timeout=5)
        finally:
            self.process.stdout.close()
        # Verify lock release independently; a killed docker CLI does not prove
        # mysql inside the container disconnected. Kill ONLY our SQL connection
        # if necessary, after matching its exact owned locked primary row.
        if self.connection is not None:
            q = ("SELECT COUNT(*) FROM performance_schema.data_locks l "
                 "JOIN performance_schema.threads t ON t.THREAD_ID=l.THREAD_ID "
                 f"WHERE t.PROCESSLIST_ID={self.connection} AND l.OBJECT_SCHEMA='market' AND l.OBJECT_NAME='seckill_outbox' "
                 f"AND l.INDEX_NAME='PRIMARY' AND l.LOCK_DATA='{self.intent}'")
            if self.p.sql(q).strip() != '0':
                self.p.sql(f'KILL CONNECTION {exact_id(self.connection)}')
            phase('lock-released', lambda: self.p.sql(q).strip(), lambda n: n == '0', timeout=10)
        if failure is not None:
            raise RuntimeError('lock required error-path release; evidence retained') from None


def cleanup_loser(private, activity, tenant, voucher, intent):
    private.owned(activity)
    # Private.cleanup uses a ticket JOIN and cannot see this no-ticket intent.
    # Require exact ID, payload identity, owner+run and DONE before deleting it.
    where = (f"b.id={exact_id(intent)} AND b.kind=3 AND b.status=2 AND b.voucher_no='{voucher_id(voucher)}' "
             f"AND JSON_EXTRACT(b.payload,'$.activity_id')={exact_id(activity)} "
             f"AND JSON_EXTRACT(b.payload,'$.tenant_id')={exact_id(tenant)} "
             f"AND JSON_UNQUOTE(JSON_EXTRACT(b.payload,'$.voucher'))='{voucher}' "
             f"AND a.owner='{OWNER}' AND a.run_id='{private.run}'")
    join = ' FROM market.seckill_outbox b JOIN ai_gateway.r4_owned_activities a ON a.activity_id=JSON_EXTRACT(b.payload,\'$.activity_id\') WHERE '
    require(private.sql('SELECT COUNT(*)' + join + where).strip() == '1', 'refuse unfinished/unowned loser cleanup')
    private.sql('DELETE b' + join + where)
    require(not any(r['voucher'] == voucher for r in private.outboxes(activity)), 'loser intent cleanup failed')


def run():
    p = RecoveryPrivate()
    p.run = 'r4recovery-' + secrets.token_hex(6)
    users, activities = [], []
    lock = None
    restore = False
    success = False
    buyer_gap = None
    identity, state = p.consumer_id()
    consumer_host = p.consumer_sql_host(identity)
    require(state['Running'], 'private consumer must already be running')
    phase('initial-consumer-ready', lambda: p.ready(identity), bool)
    sql_lock_timeout = int(p.sql('SELECT @@GLOBAL.innodb_lock_wait_timeout').strip())
    sql_disconnect_timeout = disconnect_budget(sql_lock_timeout)
    print(f'CONSUMER_ID={identity} SQL_LOCK_WAIT_TIMEOUT={sql_lock_timeout} '
          f'SQL_DISCONNECT_BOUND={sql_disconnect_timeout} HOLDER_IDLE_BOUND={sql_disconnect_timeout + 180}', flush=True)
    require(p.sql("SELECT @@performance_schema").strip() == '1', 'performance_schema required for crash proof')
    # Verify observability exists before any fixture or deliberate corruption.
    p.sql("SELECT COUNT(*) FROM performance_schema.data_lock_waits; SELECT COUNT(*) FROM performance_schema.data_locks; SELECT COUNT(*) FROM performance_schema.threads")
    print('RUN_ID=' + p.run, flush=True)
    try:
        name = p.run + '-a'
        token = p.http('POST', '/auth/register', body={'username': name, 'password': secrets.token_hex(16)}, quiet=True)['session_token']
        row = p.sql(f"SELECT u.id,u.tenant_id,k.id,s.id,k.key_hash FROM ai_gateway.portal_users u JOIN ai_gateway.api_keys k ON k.tenant_id=u.tenant_id JOIN ai_gateway.portal_sessions s ON s.user_id=u.id AND s.api_key_id=k.id WHERE u.username='{name}' AND k.name='__browser_session'").split()
        require(len(row) == 5, 'owned buyer fixture identity ambiguous')
        tenant = int(row[1])
        users.append((int(row[0]), tenant, name, int(row[2]), int(row[3]), row[4]))
        # Use a REAL valid first reservation/order, then authority-driven expiry.
        activity = p.activity(p.run, 'conflict-recovery', 113, 2)
        activities.append(activity)
        winner = voucher_id(p.http('POST', f'/seckill/{activity}/buy', token, expected=202)['voucher'])
        phase('prior-order-created', lambda: p.sql(f"SELECT COUNT(*) FROM market.mall_orders o JOIN market.seckill_orders s ON o.order_no=s.voucher_no JOIN market.seckill_outbox b ON b.voucher_no=s.voucher_no AND b.kind=1 WHERE s.activity_id={activity} AND s.tenant_id={tenant} AND s.voucher_no='{winner}' AND s.status=2 AND o.status=1 AND o.kind=3 AND b.status=2").strip(), lambda n: n == '1')
        p.age(winner)
        p.age(winner, authority=True)
        phase('prior-authority-timeout', lambda: p.sql(f"SELECT s.status,o.status,o.closed_reason FROM market.seckill_orders s JOIN market.mall_orders o ON o.order_no=s.voucher_no WHERE s.activity_id={activity} AND s.tenant_id={tenant} AND s.voucher_no='{winner}'").strip(), lambda s: s == '5\t5\t1', timeout=150)
        # Restore the immutable ticket time to the REAL original create snapshot.
        p.sql(f"UPDATE market.seckill_orders s JOIN market.seckill_outbox b ON b.voucher_no=s.voucher_no AND b.kind=1 JOIN ai_gateway.r4_owned_activities a ON a.activity_id=s.activity_id SET s.created_at=FROM_UNIXTIME(JSON_EXTRACT(b.payload,'$.created_ms')/1000) WHERE s.voucher_no='{winner}' AND s.tenant_id={tenant} AND a.owner='{OWNER}' AND a.run_id='{p.run}'")
        phase('prior-restock-complete', lambda: p.outboxes(activity), lambda rows: len(rows) == 2 and {(r['voucher'], r['kind'], r['status']) for r in rows} == {(winner, 1, 2), (winner, 2, 2)})
        baseline = p.redis_state(activity)
        require(baseline == {'stock': 2, 'buyer': {str(tenant): winner}, 'pending': {}, 'restocked': [winner]}, 'baseline stock/restock/buyer mismatch')
        require(p.sql(f'SELECT total_stock,sold_stock FROM market.seckill_activities WHERE id={activity}').strip() == '2\t0', 'baseline counter mismatch')
        winner_before = p.winner(activity, tenant, winner)
        before_rows = p.outboxes(activity)
        print(f'BASELINE activity={activity} winner={winner} tenant={tenant} total=2 sold=0 stock=2 restock_intents=1 restocked=1', flush=True)
        p.http('POST', f'/seckill/{activity}/buy', token, expected=409, code='MALL_40003')
        buyer_gap = (activity, tenant, winner)
        p.buyer_cas(activity, tenant, winner, '')
        loser = voucher_id(p.http('POST', f'/seckill/{activity}/buy', token, expected=202)['voucher'])
        buyer_gap = None
        require(loser != winner, 'second reservation must have new voucher')
        # Logs are observed for exact voucher/category, not arbitrary delays or
        # counter-only inference. Do not print raw logs (potential secret data).
        def conflict_seen():
            _, logs = p.command(['logs', '--no-color', '--since', '10m', SERVICE])
            for line in logs.splitlines():
                start = line.find('{')
                if start < 0:
                    continue
                try:
                    entry = json.loads(line[start:])
                    event = json.loads(entry.get('payload', '{}'))
                except (ValueError, TypeError):
                    continue
                if entry.get('category') == 'buyer_conflict' and event.get('voucher') == loser and event.get('activity_id') == activity and event.get('tenant_id') == tenant:
                    return True
            return False
        phase('actual-buyer-conflict', conflict_seen, bool)
        restore = True  # Set before stop, including partial/failed stop.
        p.consumer_action('stop', identity)
        phase('consumer-stopped', lambda: p.consumer_id()[1]['Running'], lambda running: not running, timeout=15)
        reserved = p.redis_state(activity)
        require(reserved['stock'] == baseline['stock'] - 1 and reserved['buyer'] == {str(tenant): loser}
                and list(reserved['pending']) == [loser] and reserved['restocked'] == [winner], 'second reservation did not deduct exactly one unit')
        original = reserved['pending'][loser]
        event = json.loads(original)
        require(event['voucher'] == loser and event['activity_id'] == activity and event['tenant_id'] == tenant, 'loser snapshot identity mismatch')
        require(p.outboxes(activity) == before_rows and p.winner(activity, tenant, winner) == winner_before, 'conflict changed winner/intents')
        require(p.sql(f"SELECT (SELECT COUNT(*) FROM market.seckill_orders WHERE voucher_no='{loser}'),(SELECT COUNT(*) FROM market.mall_orders WHERE order_no='{loser}')").strip() == '0\t0', 'loser unexpectedly persisted')
        unknown = 'M' + time.strftime('%Y%m%d%H%M%S') + f'{secrets.randbelow(999999) + 1:06d}'
        require(unknown not in (winner, loser), 'unknown voucher collision')
        p.ctl_checked('resolve-conflict', f'-activity={activity}', f'-voucher={unknown}', expected=2)
        require(p.redis_state(activity) == reserved and p.outboxes(activity) == before_rows
                and p.winner(activity, tenant, winner) == winner_before, 'unknown resolver mutated state')
        p.buyer_cas(activity, tenant, loser, winner)
        wrong_owner = p.redis_state(activity)
        p.ctl_checked('resolve-conflict', f'-activity={activity}', f'-voucher={loser}', expected=2)
        require(p.redis_state(activity) == wrong_owner and p.outboxes(activity) == before_rows
                and p.winner(activity, tenant, winner) == winner_before, 'wrong-owner resolver mutated state')
        p.buyer_cas(activity, tenant, winner, loser)
        print('PHASE=unknown-and-wrong-owner-refusals verified no mutation', flush=True)
        result = p.ctl_checked('resolve-conflict', f'-activity={activity}', f'-voucher={loser}')
        intent = result['intent_id']
        require(result == {'activity_id': activity, 'voucher': loser, 'tenant_id': tenant, 'intent_id': intent, 'intent_done': False}, 'CLI authorization result mismatch')
        require(p.ctl_checked('resolve-conflict', f'-activity={activity}', f'-voucher={loser}') == result, 'CLI intent replay not idempotent')
        rows = p.outboxes(activity)
        require(len(rows) == 3 and rows[:2] == before_rows and rows[2] == {'id': intent, 'voucher': loser, 'kind': 3, 'status': 1, 'retry': 0,
                'payload': {'activity_id': activity, 'tenant_id': tenant, 'voucher': loser, 'pending_event': original}}, 'exact durable authorization mismatch')
        require(p.redis_state(activity) == reserved, 'resolver applied Redis directly')
        lock = RowLock(p, activity, intent, loser, consumer_host=consumer_host, disconnect_timeout=sql_disconnect_timeout)
        lock.acquire()
        # A normal separate session sees COMMITTED pending row while lock held.
        require(p.outboxes(activity) == rows, 'lock hid/changed committed intent')
        p.consumer_action('start', identity)
        phase('redis-applied-before-done', lambda: p.redis_state(activity), lambda s: applied_state(s, baseline['stock'], winner, loser, tenant), timeout=45)
        require(p.outboxes(activity) == rows, 'intent not still pending at crash boundary')
        # Observe blocking UPDATE last, then SIGKILL while lock remains held.
        phase('worker-mark-done-blocked', lock.blocked, bool, timeout=20)
        p.consumer_action('kill', identity)
        phase('consumer-actual-sigkill', lambda: p.consumer_id()[1], lambda s: not s['Running'] and s['ExitCode'] == 137, timeout=15)
        # Do not release while an UPDATE from the DEAD consumer still exists:
        # it could finish after unlock and falsely count as restart replay.
        phase('killed-worker-sql-disconnected', lock.disconnected, bool, timeout=lock.disconnect_timeout)
        require(p.outboxes(activity) == rows and applied_state(p.redis_state(activity), baseline['stock'], winner, loser, tenant), 'crash boundary evidence mismatch')
        print(f'CRASH intent={intent} status=1 retry=0 stock=2 pending=0 restocked=2 exit=137', flush=True)
        lock.close()
        lock = None
        # Old observed SQL is gone and lock is released, but consumer still dead.
        # Prove pending intent persists in this gap BEFORE starting new worker.
        require(not p.consumer_id()[1]['Running'] and p.outboxes(activity) == rows, 'intent completed before restart')
        print(f'PRE_RESTART intent={intent} status=1 retry=0 consumer_running=false old_sql_gone=true lock_released=true', flush=True)
        p.consumer_action('start', identity)
        print(f'RESTART_STARTED consumer={identity} intent={intent}', flush=True)
        phase('restarted-consumer-ready', lambda: p.ready(identity), bool)
        phase('guarded-compensation-replay-done', lambda: p.outboxes(activity), lambda rs: len(rs) == 3 and rs[:2] == before_rows and rs[2] == dict(rows[2], status=2), timeout=60)
        print(f'REPLAY_DONE activity={activity} intent={intent} status=2 retry=0 stock={p.redis_state(activity)["stock"]}', flush=True)
        require(applied_state(p.redis_state(activity), baseline['stock'], winner, loser, tenant), 'replay returned extra unit or cleared lifetime buyer')
        require(p.winner(activity, tenant, winner) == winner_before, 'replay changed prior winner')
        require(p.sql(f'SELECT total_stock,sold_stock FROM market.seckill_activities WHERE id={activity}').strip() == '2\t0', 'compensation changed SQL stock counter')
        p.http('POST', f'/seckill/{activity}/buy', token, expected=409, code='MALL_40003')
        settled = p.redis_state(activity)
        p.ctl_checked('resolve-conflict', f'-activity={activity}', f'-voucher={loser}', expected=2)
        require(p.redis_state(activity) == settled and p.outboxes(activity)[2] == dict(rows[2], status=2), 'post-done refusal mutated settled state')
        # Reconcile reads all activities but assert ONLY our fresh owned activity.
        rc, out = p.command(['run', '--rm', '--no-deps', 'seckillctl', 'reconcile'], ok=(0, 1))
        require(not any(d['activity_id'] == activity for d in json.loads(out)), 'owned activity still has reconciliation differences')
        print('PHASE=replay-exactly-once preserved prior winner and lifetime buyer; owned reconcile clean', flush=True)
        cleanup_loser(p, activity, tenant, loser, intent)
        p.cleanup(activities, users)
        require(p.sql(f"SELECT COUNT(*) FROM market.seckill_outbox WHERE voucher_no IN ('{winner}','{loser}')").strip() == '0', 'owned outbox cleanup incomplete')
        require(all(p.redis('EXISTS', f'seckill:{k}:{activity}').strip() == '0' for k in ('stock', 'buyer', 'meta', 'pending', 'pending_tries', 'restocked', 'closed')), 'owned Redis cleanup incomplete')
        require(p.sql(f"SELECT (SELECT COUNT(*) FROM market.seckill_activities WHERE id={activity}),"
                      f"(SELECT COUNT(*) FROM ai_gateway.r4_owned_activities WHERE activity_id={activity}),"
                      f"(SELECT COUNT(*) FROM ai_gateway.portal_users WHERE username='{name}')").strip() == '0\t0\t0',
                'owned activity/user cleanup incomplete')
        phase('final-consumer-ready', lambda: p.ready(identity), bool)
        print(f'CLEANUP_COMPLETE run={p.run} activity={activity} intent={intent} owned_rows=0 owned_keys=0 consumer_ready=true', flush=True)
        success = True
        restore = False
        print('R4 CONFLICT RECOVERY: PASS (actual crash/restart, owned fixtures cleaned)', flush=True)
    finally:
        # No forced data cleanup on failure: retain exact run IDs/rows/keys for
        # inspection, but ALWAYS release lock and restore originally live worker.
        try:
            if buyer_gap is not None:
                a, t, w = buyer_gap
                # A failed HTTP transport may STILL have reserved. Restore only
                # an absent marker; never overwrite a real new reservation.
                current = p.redis_state(a)
                if str(t) not in current['buyer']:
                    p.buyer_cas(a, t, '', w)
        finally:
            try:
                if lock is not None:
                    lock.close()
            finally:
                if restore:
                    p.consumer_action('start', identity)
                    phase('error-path-consumer-restored', lambda: p.ready(identity), bool)
                if not success:
                    print('EVIDENCE_RETAINED run=' + p.run + ' activities=' + ','.join(map(str, activities)), flush=True)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--controller-ready', action='store_true', help='explicit permission after private images/smoke are ready')
    args = parser.parse_args(argv)
    if not args.controller_ready:
        parser.error('runtime UNRUN: controller permission required (--controller-ready)')
    def interrupted(_signum, _frame):
        raise KeyboardInterrupt('recovery probe interrupted')
    signal.signal(signal.SIGTERM, interrupted)
    try:
        run()
    except (RuntimeError, KeyboardInterrupt):
        # Deliberately omit raw exception/HTTP/driver text: it may carry secrets.
        print('R4 CONFLICT RECOVERY: FAIL; inspect last verified phase and retained owned run', flush=True)
        return 1
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
