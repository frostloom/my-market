"""Pure fixtures only: never calls the real Docker, SQL, Redis or network."""
import copy
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]


def load_launcher():
    spec = importlib.util.spec_from_file_location('r4_verify_deploy', ROOT / 'scripts/r4_verify_deploy.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class Fixture:
    def __init__(self, root):
        self.root = root
        self.calls = []
        self.sql = 'task9-020a775-r4-seckill\n'
        self.redis = self.sql
        self.ids = []
        self.containers = {}
        self.volumes = {}
        self.config = {'services': {}}
        for service, port, volume, target in (
            ('mysql', '3306/tcp', 'sql-private', '/var/lib/mysql'),
            ('redis', '6379/tcp', 'redis-private', '/data'),
            ('kafka', '39092/tcp', 'kafka-private', '/var/lib/kafka/data'),
            ('rmq-namesrv', None, 'rmq-namesrv-private', '/data'),
            ('rmq-broker', None, 'rmq-broker-private', '/data'),
            ('rmq-proxy', '8081/tcp', 'rmq-proxy-private', '/data'),
        ):
            cid = service + '-id'
            self.ids.append(cid)
            name = 'my-market-r4-verify_' + volume
            labels = {'com.docker.compose.project': 'my-market-r4-verify',
                      'com.docker.compose.project.working_dir': str(root / 'deploy/compose'),
                      'com.docker.compose.service': service,
                      'r4.verification.owner': 'task9-020a775-r4-seckill'}
            ports = {port: [{'HostIp': '127.0.0.1', 'HostPort': {'mysql': '23307', 'redis': '26381', 'kafka': '39092', 'rmq-proxy': '28081'}[service]}]} if port else {}
            self.containers[cid] = {'Id': cid, 'Config': {'Labels': labels},
                                    'State': {'Running': True, 'Health': {'Status': 'healthy'}},
                                    'Mounts': [{'Type': 'volume', 'Name': name, 'Destination': target}],
                                    'NetworkSettings': {'Ports': ports}}
            self.volumes[name] = {'Name': name, 'Labels': {'com.docker.compose.project': 'my-market-r4-verify', 'com.docker.compose.volume': volume, 'r4.verification.owner': 'task9-020a775-r4-seckill'}}

    def run(self, command, **kwargs):
        self.calls.append((command, kwargs))
        if command[:2] == ['git', 'check-ignore']:
            return subprocess.CompletedProcess(command, 0, '', '')
        if command[:2] == ['docker', 'ps']:
            out = '\n'.join(self.ids)
        elif command[:2] == ['docker', 'inspect']:
            out = json.dumps([self.containers[cid] for cid in command[2:]])
        elif command[:3] == ['docker', 'volume', 'ls']:
            out = '\n'.join(self.volumes)
        elif command[:3] == ['docker', 'volume', 'inspect']:
            out = json.dumps([self.volumes[name] for name in command[3:]])
        elif command[:2] == ['docker', 'exec']:
            out = ('22\n' if 'information_schema.tables' in (kwargs.get('input') or '') else self.sql) if command[3] == 'mysql-id' else self.redis
        elif 'config' in command:
            out = json.dumps(self.config)
        else:
            out = ''
        return subprocess.CompletedProcess(command, 0, out, '')

    def writes(self):
        return [cmd for cmd, _ in self.calls if any(word in cmd for word in ('build', 'up', '--private'))]


class GuardTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix='r4-deploy-pure-')
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve()
        compose = self.root / 'deploy/compose'
        compose.mkdir(parents=True)
        self.envfile = compose / '.env.r4-verify'
        self.envfile.write_text('# inert fixture; no real credentials\n')
        self.envfile.chmod(0o600)
        self.fixture = Fixture(self.root)
        self.module = load_launcher()

    def guard(self):
        return self.module.PrivateDeployment(self.root, self.fixture.run)

    def test_default_check_is_readonly(self):
        self.guard().execute('check')
        self.assertEqual(self.fixture.writes(), [])
        self.assertEqual(sum(cmd[:2] == ['docker', 'exec'] for cmd, _ in self.fixture.calls), 2)

    def test_apply_only_private_after_all_guards(self):
        self.guard().execute('apply')
        writes = self.fixture.writes()
        self.assertEqual(writes, [['bash', str(self.root / 'scripts/schema-apply.sh'), '--private']])
        queries = [kw['input'] for cmd, kw in self.fixture.calls if cmd[:2] == ['docker', 'exec'] and 'sh' in cmd]
        self.assertEqual(len(queries), 1)
        self.assertIn('r4_verification_ownership', queries[0])
        self.assertNotIn('MYSQL_ROOT_PASSWORD=', ' '.join(writes[0]))

    def test_unknown_action_before_connection(self):
        with self.assertRaises(ValueError):
            self.guard().execute('down')
        self.assertEqual(self.fixture.calls, [])

    def test_fail_closed_ownership_before_write(self):
        mutations = [
            lambda: setattr(self.fixture, 'ids', []),
            lambda: self.fixture.containers['mysql-id']['Config']['Labels'].update({'r4.verification.owner': 'wrong'}),
            lambda: self.fixture.containers['mysql-id']['Config']['Labels'].update({'com.docker.compose.project': 'my-market'}),
            lambda: self.fixture.containers['mysql-id']['Config']['Labels'].update({'com.docker.compose.project.working_dir': '/original'}),
            lambda: self.fixture.containers['mysql-id']['NetworkSettings']['Ports']['3306/tcp'][0].update({'HostPort': '3307'}),
            lambda: self.fixture.containers['redis-id']['NetworkSettings']['Ports']['6379/tcp'][0].update({'HostIp': '0.0.0.0'}),
            lambda: self.fixture.volumes['my-market-r4-verify_sql-private']['Labels'].update({'r4.verification.owner': 'wrong'}),
            lambda: self.fixture.volumes['my-market-r4-verify_sql-private']['Labels'].update({'com.docker.compose.project': 'my-market'}),
            lambda: self.fixture.containers['mysql-id']['Mounts'][0].update({'Type': 'bind'}),
            lambda: self.fixture.containers['mysql-id']['Mounts'][0].update({'Name': 'original-volume'}),
            lambda: self.fixture.containers['mysql-id']['State'].update({'Running': False}),
            lambda: setattr(self.fixture, 'sql', ''),
            lambda: setattr(self.fixture, 'redis', 'wrong'),
        ]
        for index, mutation in enumerate(mutations):
            for action in ('apply', 'deploy'):
                with self.subTest(index=index, action=action):
                    self.fixture = Fixture(self.root)
                    mutation()
                    with self.assertRaises(self.module.GuardError):
                        self.guard().execute(action)
                    self.assertEqual(self.fixture.writes(), [])

    def test_env_permissions_and_ignore_before_connection(self):
        self.envfile.chmod(0o644)
        with self.assertRaises(self.module.GuardError):
            self.guard().execute('apply')
        self.assertEqual(self.fixture.calls, [])
        self.envfile.chmod(0o600)
        with mock.patch.object(self.fixture, 'run', return_value=subprocess.CompletedProcess([], 1, '', 'secret')):
            with self.assertRaises(self.module.GuardError):
                self.guard().execute('apply')
        self.assertEqual(self.fixture.writes(), [])

    def test_env_symlink_rejected(self):
        target = self.root / 'fixture-env'
        self.envfile.rename(target)
        self.envfile.symlink_to(target)
        with self.assertRaises(self.module.GuardError):
            self.guard().execute('apply')
        self.assertEqual(self.fixture.calls, [])

    def configure_deploy(self):
        services = self.fixture.config['services']
        for service in self.module.APP_SERVICES + ('seckillctl',):
            services[service] = {'image': 'my-market-r4-verify/' + service + ':task10-reviewed-source',
                                 'labels': {'r4.verification.owner': self.module.OWNER}, 'environment': {}}
        for service, values in self.module.DEPLOY_ENV.items():
            services[service]['environment'].update(values)
        services['mall-bff']['environment'].update(MALL_ADMIN_ORIGIN='http://127.0.0.1:28090', MALL_ADMIN_CSRF_SECRET='fixture-only-' * 3)
        for service in self.module.INIT_SERVICES:
            services[service] = {'image': 'my-market-r4-verify/rocketmq:5.5.1-arm64-task1', 'labels': {'r4.verification.owner': self.module.OWNER}}

    def test_deploy_selective_and_initializers_before_apps(self):
        self.configure_deploy()
        self.guard().execute('deploy')
        commands = self.fixture.writes()
        self.assertEqual(commands[0][-8:], ['build', *self.module.APP_SERVICES, 'seckillctl'])
        self.assertTrue(all(cmd[:2] == ['docker', 'compose'] and 'my-market-r4-verify' in cmd for cmd in commands))
        self.assertTrue(all('--no-deps' in cmd for cmd in commands[1:]))
        self.assertTrue(all(not any(word in cmd for word in ('billing', 'gateway', 'mysql', 'redis', 'kafka', 'rmq-broker', 'rmq-proxy')) for cmd in commands))
        for init in self.module.INIT_SERVICES:
            self.assertLess(next(i for i, cmd in enumerate(commands) if init in cmd), next(i for i, cmd in enumerate(commands) if 'up' in cmd and 'mall-goods' in cmd))

    def test_unset_flags_stale_tag_or_wrong_config_no_writes(self):
        for mutation in (
            lambda: self.fixture.config['services']['mall-order']['environment'].update(ORDER_MANAGED_QUOTES='off'),
            lambda: self.fixture.config['services']['mall-bff']['environment'].update(MALL_ADMIN_CSRF_SECRET=''),
            lambda: self.fixture.config['services']['mall-order'].update(image='my-market-r4-verify/mall-order:020a775-task9'),
            lambda: self.fixture.config['services']['mall-order']['environment'].update(MALLMQ_ENDPOINT='original:8081'),
        ):
            self.fixture = Fixture(self.root)
            self.configure_deploy()
            mutation()
            with self.assertRaises(self.module.GuardError):
                self.guard().execute('deploy')
            self.assertEqual(self.fixture.writes(), [])

    def test_failure_does_not_print_subprocess_secrets(self):
        with mock.patch.object(self.fixture, 'run', return_value=subprocess.CompletedProcess([], 2, 'password-secret', 'token-secret')):
            with self.assertRaises(self.module.GuardError) as error:
                self.guard().execute('apply')
        self.assertNotIn('secret', str(error.exception))


class SourceContracts(unittest.TestCase):
    def test_compose_off_and_admin_unset(self):
        text = (ROOT / 'deploy/compose/docker-compose.r4-verify.yml').read_text()
        for flag in ('ORDER_MANAGED_QUOTES', 'ORDER_PROVIDER_REFUNDS', 'SECKILL_MANAGED_INGRESS', 'SECKILL_MANAGED_TASKS'):
            self.assertIn(flag + ': ${' + flag + ':-off}', text)
        for key in ('MALL_ADMIN_ORIGIN', 'MALL_ADMIN_CSRF_SECRET'):
            self.assertIn(key + ': ${' + key + ':-}', text)

    def test_schema_private_guard_before_any_sql_and_legacy_untouched(self):
        text = (ROOT / 'scripts/schema-apply.sh').read_text()
        self.assertIn('--private', text)
        self.assertLess(text.index('r4_verify_deploy.py'), text.index("sql 'SELECT 1'"))
        self.assertIn('MYSQL_PWD="$MYSQL_ROOT_PASSWORD" exec mysql', text)
        self.assertIn('DC=(docker compose -f "$ROOT/deploy/compose/docker-compose.yml")', text)
        baseline = ROOT / '.superpowers/sdd/2026-11-29-商城RocketMQ与秒杀到期改价/task-1011-baseline/files/scripts/schema-apply.sh'
        self.assertEqual(text[text.index('# Compare ordered column'):], baseline.read_text()[baseline.read_text().index('# Compare ordered column'):])


class PrivateSchemaMockTests(unittest.TestCase):
    """Execute copied shell + inert transport shim, with no real credential."""
    SHIM = r'''#!/usr/bin/env python3
import json, os, pathlib, sys
root = pathlib.Path(os.environ['PURE_SCHEMA_ROOT'])
args = sys.argv[1:]
assert args[0] == 'compose'
assert '--env-file' in args and args[args.index('-p') + 1] == 'my-market-r4-verify'
assert args[args.index('-f') + 1].endswith('docker-compose.r4-verify.yml')
assert 'docker-compose.yml' not in ' '.join(args)
assert 'MYSQL_PWD=' not in ' '.join(args[:args.index('sh')])
with (root / 'queries.jsonl').open('a') as log:
    log.write(json.dumps(args) + '\n')
count = int((root / 'count').read_text())
if '-e' not in args:
    ddl = sys.stdin.read()
    with (root / 'ddl.jsonl').open('a') as log:
        log.write(json.dumps(ddl) + '\n')
    assert ddl in ('-- alter011\n', '-- alter012\n')
    (root / 'count').write_text(str(count + 1))
    raise SystemExit(0)
q = args[args.index('-e') + 1]
if q == "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market'":
    print(count)
elif 'SELECT NOT EXISTS' in q:
    print('1')
elif 'GROUP_CONCAT(CONCAT(column_name' in q:
    print('0' if os.environ.get('PURE_BAD_LAYOUT') == '1' else '1')
elif 'information_schema.check_constraints' in q or q == 'SELECT 1':
    print('1')
elif 'information_schema.columns' in q:
    if 'fulfillment_tasks' in q: print('6')
    elif 'seckill_outbox' in q: print('4')
    elif 'sale_mode' in q: print('11')
    elif 'current_quote_version' in q: print('2')
    else: raise AssertionError(q)
elif 'information_schema.statistics' in q: print('2')
elif 'information_schema.tables' in q:
    if 'mall_promotion_deadlines' in q: print(int(count >= 21))
    elif 'mall_legacy_cutovers' in q: print(int(count >= 22))
    else: print('2')
elif q == 'SELECT COUNT(*) FROM market.categories': print('6')
elif 'GROUP_CONCAT(name ORDER BY sort)' in q: print('fixture-categories')
else: raise AssertionError(q)
'''

    def run_shell(self, count, bad_layout=False, guard_exit=0, arguments=('--private',)):
        with tempfile.TemporaryDirectory(prefix='r4-private-schema-pure-') as directory:
            root = Path(directory)
            scripts = root / 'scripts'
            scripts.mkdir()
            compose = root / 'deploy/compose'
            compose.mkdir(parents=True)
            spec = root / 'docs/spec'
            spec.mkdir(parents=True)
            binary = root / 'bin'
            binary.mkdir()
            shell = scripts / 'schema-apply.sh'
            shell.write_bytes((ROOT / 'scripts/schema-apply.sh').read_bytes())
            (scripts / 'r4_verify_deploy.py').write_text('raise SystemExit(' + str(guard_exit) + ')\n')
            (spec / 'db-schema.sql').write_text('-- full schema must never execute\n')
            for name in ('004-seckill-outbox', '005-mall-message-tasks', '006-order-task-execution', '007-goods-promotion', '008-order-quotes', '009-seckill-create-lease', '010-provider-refunds', '011-promotion-deadlines', '012-legacy-cutovers'):
                (scripts / ('alter-' + name + '.sql')).write_text('-- alter' + name[:3] + '\n')
            (binary / 'docker').write_text(self.SHIM)
            (binary / 'docker').chmod(0o700)
            (root / 'count').write_text(str(count))
            env = {'PATH': str(binary) + os.pathsep + os.environ['PATH'], 'PURE_SCHEMA_ROOT': str(root),
                   'PURE_BAD_LAYOUT': str(int(bad_layout)), 'PYTHONDONTWRITEBYTECODE': '1'}
            result = subprocess.run(['bash', str(shell), *arguments], cwd=root, env=env, capture_output=True, text=True, timeout=60)
            ddls = [json.loads(line) for line in (root / 'ddl.jsonl').read_text().splitlines()] if (root / 'ddl.jsonl').exists() else []
            queries = (root / 'queries.jsonl').read_text() if (root / 'queries.jsonl').exists() else ''
            return result, ddls, queries

    def test_private_20_21_22_exact_incremental_and_no_replay(self):
        for count, expected in ((20, ['-- alter011\n', '-- alter012\n']), (21, ['-- alter012\n']), (22, [])):
            with self.subTest(count=count):
                result, ddls, queries = self.run_shell(count)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual(ddls, expected)
                self.assertIn('GROUP_CONCAT(CONCAT(column_name', queries)
                self.assertIn('information_schema.check_constraints', queries)

    def test_wrong_exact_shape_zero_ddl(self):
        result, ddls, queries = self.run_shell(20, bad_layout=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(ddls, [])
        self.assertIn('GROUP_CONCAT(CONCAT(column_name', queries)

    def test_private_empty_or_partial_count_zero_ddl(self):
        for count in (0, 19, 23):
            result, ddls, _ = self.run_shell(count)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(ddls, [])

    def test_failed_owner_or_unknown_args_zero_connection(self):
        for arguments, guard in ((('--private',), 1), (('--unknown',), 0), (('--private', '--apply'), 0)):
            result, ddls, queries = self.run_shell(20, guard_exit=guard, arguments=arguments)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(ddls, [])
            self.assertEqual(queries, '')


if __name__ == '__main__':
    unittest.main()
