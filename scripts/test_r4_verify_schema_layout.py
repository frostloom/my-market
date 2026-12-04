"""Execute the copied private wrapper with fake Docker, never the live stack."""
import os
import pathlib
import subprocess
import sys
import tempfile
import unittest

ROOT = pathlib.Path(__file__).resolve().parents[1]

DOCKER = r'''#!/usr/bin/env python3
import os, pathlib, subprocess, sys
args = sys.argv[1:]
root = pathlib.Path(os.environ['TEST_WRAPPER_ROOT'])
if args[0] == 'ps':
    print('owned-test-container')
elif args[0] == 'inspect':
    if 'working_dir' in args[2]:
        print(root / 'deploy/compose')
    else:
        print('task9-020a775-r4-seckill')
elif args[:2] == ['volume', 'ls']:
    print('owned-test-volume')
elif args[:2] == ['volume', 'inspect']:
    print('task9-020a775-r4-seckill')
elif args[0] == 'compose':
    if 'exec' in args and 'sh' in args:
        script = args[args.index('-c') + 1]
        if 'information_schema.tables' in script:
            # Run the EXACT wrapper shell acceptance, with only mysql faked.
            # No credential is supplied or read; fake mysql returns a count.
            env = os.environ.copy()
            env['MYSQL_ROOT_PASSWORD'] = 'fake-test-only'
            print('COUNT_CHECK_EXECUTED', flush=True)
            sys.exit(subprocess.run(['bash', '-c', script], env=env).returncode)
        # Seed commands are inert: consume stdin without SQL or Docker effects.
        sys.stdin.read()
    # config/build/up/redis/ps are inert transport commands in this fixture.
else:
    raise SystemExit('unexpected fake Docker operation')
'''


class PrivateWrapperSchemaLayout(unittest.TestCase):
    def run_wrapper(self, count):
        with tempfile.TemporaryDirectory(prefix='r4-schema-layout-') as directory:
            root = pathlib.Path(directory)
            scripts, compose, binary = root / 'scripts', root / 'deploy/compose', root / 'bin'
            for path in (scripts, compose, binary):
                path.mkdir(parents=True)
            # Only the public wrapper is copied, never real env/compose/seeds.
            (scripts / 'r4-verify-stack.sh').write_bytes((ROOT / 'scripts/r4-verify-stack.sh').read_bytes())
            for name in ('seed-plans.sql', 'seed-goods.sql'):
                (scripts / name).write_text('-- fake inert fixture\n')
            (compose / 'docker-compose.r4-verify.yml').write_text('# fake inert compose\n')
            envfile = compose / '.env.r4-verify'
            envfile.write_text('# fake fixture, no credentials\n')
            envfile.chmod(0o600)
            shims = {
                'docker': DOCKER,
                'stat': '#!/bin/sh\nprintf "600\\n"\n',
                'git': '#!/bin/sh\n[ "$1" = check-ignore ] || exit 2\n',
                'mysql': '#!/bin/sh\nprintf "%s\\n" "$TEST_TABLE_COUNT"\n',
            }
            for name, text in shims.items():
                path = binary / name
                path.write_text(text)
                path.chmod(0o700)
            env = os.environ.copy()
            # Restrict to harmless fixture tools; no live/private env is copied.
            for key in ('MYSQL_ROOT_PASSWORD', 'MYSQL_PWD', 'CONTROL_PLANE_TOKEN', 'PAY_CALLBACK_SECRET'):
                env.pop(key, None)
            env.update(PATH=str(binary) + os.pathsep + os.environ['PATH'], TEST_WRAPPER_ROOT=str(root), TEST_TABLE_COUNT=str(count))
            result = subprocess.run(['bash', str(scripts / 'r4-verify-stack.sh')], env=env,
                                    cwd=root, text=True, capture_output=True, timeout=10)
            self.assertIn('COUNT_CHECK_EXECUTED', result.stdout, result.stderr)
            return result

    def test_twentytwo_tables_accepts(self):
        result = self.run_wrapper(22)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('PRIVATE R4 STACK READY', result.stdout)

    def test_ten_tables_rejects(self):
        result = self.run_wrapper(10)
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn('PRIVATE R4 STACK READY', result.stdout)

    def test_partial_tables_rejects(self):
        result = self.run_wrapper(11)
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn('PRIVATE R4 STACK READY', result.stdout)


class PrivateSuiteSchemaLayout(unittest.TestCase):
    def run_suite(self, count):
        with tempfile.TemporaryDirectory(prefix='r4-suite-layout-') as directory:
            root = pathlib.Path(directory)
            scripts = root / 'scripts'
            scripts.mkdir()
            (scripts / 'r4_verify_suite.py').write_bytes((ROOT / 'scripts/r4_verify_suite.py').read_bytes())
            # Import a fake module beside the copied entrypoint. Do NOT modify
            # the repository Private/permissions or read any real environment.
            (scripts / 'r4_verify_common.py').write_text('''import os, pathlib
ROOT = pathlib.Path(__file__).resolve().parents[1]
class Private:
    def __init__(self):
        self.env = {'MYSQL_ROOT_PASSWORD':'fake-test-only', 'CONTROL_PLANE_TOKEN':'fake-test-only'}
    def sql(self, query):
        assert query == "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market'"
        print('SUITE_SQL_COUNT_CHECK_EXECUTED', flush=True)
        return os.environ['TEST_SUITE_COUNT'] + '\\n'
''')
            runner = root / 'fake_suite_runner.py'
            runner.write_text('''import runpy, subprocess, sys
# Execute the copied REAL suite entrypoint; only command effects are faked.
def fake_run(cmd, **kwargs):
    assert cmd[:2] == ['go', 'test']
    print('FAKE_SUITE_COMMAND_EXECUTED', flush=True)
    return subprocess.CompletedProcess(cmd, 0)
subprocess.run = fake_run
runpy.run_path(sys.argv[1], run_name='__main__')
''')
            env = {'PATH':os.environ['PATH'], 'PYTHONPATH':str(scripts), 'TEST_SUITE_COUNT':str(count),
                   'PYTHONDONTWRITEBYTECODE':'1'}
            result = subprocess.run([sys.executable, str(runner), str(scripts / 'r4_verify_suite.py')],
                                    cwd=root, env=env, capture_output=True, text=True, timeout=10)
            self.assertIn('SUITE_SQL_COUNT_CHECK_EXECUTED', result.stdout, result.stderr)
            return result

    def test_twentytwo_tables_runs_fake_commands(self):
        result = self.run_suite(22)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(result.stdout.count('FAKE_SUITE_COMMAND_EXECUTED'), 3)
        self.assertEqual(result.stdout.count('RAW_EXIT'), 3)

    def test_ten_tables_rejects_before_commands(self):
        result = self.run_suite(10)
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn('FAKE_SUITE_COMMAND_EXECUTED', result.stdout)
        self.assertNotIn('COMMAND ', result.stdout)

    def test_partial_tables_rejects_before_commands(self):
        result = self.run_suite(11)
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn('FAKE_SUITE_COMMAND_EXECUTED', result.stdout)
        self.assertNotIn('COMMAND ', result.stdout)


if __name__ == '__main__':
    unittest.main()
