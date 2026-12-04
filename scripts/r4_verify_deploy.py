#!/usr/bin/env python3
"""Owned R4 verification only. Default checks are read-only.

--apply and --deploy are later coordinator actions AFTER source review. This
launcher never changes env files, creates infra, seeds data or enables flags.
"""
import argparse
import json
from pathlib import Path
import re
import stat
import subprocess

ROOT = Path(__file__).resolve().parents[1]
PROJECT = 'my-market-r4-verify'
OWNER = 'task9-020a775-r4-seckill'
APP_SERVICES = ('mall-goods', 'mall-order', 'mall-seckill', 'mall-seckill-consumer', 'mall-bff', 'mall-order-worker')
INIT_SERVICES = ('rmq-seckill-init', 'rmq-order-init', 'rmq-promotion-init')
MQ_ENV = {'MALLMQ_ENDPOINT': 'rmq-proxy:8081', 'MALLMQ_PLAINTEXT': 'true'}
DEPLOY_ENV = {
    'mall-order': dict(MQ_ENV, ORDER_TASK_TRANSPORT='rocketmq', ORDER_MANAGED_QUOTES='on', ORDER_PROVIDER_REFUNDS='on'),
    'mall-seckill': dict(MQ_ENV, SECKILL_TRANSPORT='rocketmq', SECKILL_MANAGED_INGRESS='on'),
    'mall-seckill-consumer': dict(MQ_ENV, SECKILL_TRANSPORT='rocketmq', SECKILL_MANAGED_TASKS='on'),
    'mall-order-worker': dict(MQ_ENV, ORDER_TASK_TRANSPORT='rocketmq', ORDER_ADDR='mall-order:9112'),
}
DATA_VOLUMES = {
    'mysql': ('sql-private', '/var/lib/mysql'),
    'redis': ('redis-private', '/data'),
    'kafka': ('kafka-private', '/var/lib/kafka/data'),
    'rmq-namesrv': ('rmq-namesrv-private', '/data'),
    'rmq-broker': ('rmq-broker-private', '/data'),
    'rmq-proxy': ('rmq-proxy-private', '/data'),
}
PORTS = {'mysql': ('3306/tcp', '23307'), 'redis': ('6379/tcp', '26381'),
         'kafka': ('39092/tcp', '39092'), 'rmq-proxy': ('8081/tcp', '28081')}


class GuardError(RuntimeError):
    pass


class PrivateDeployment:
    def __init__(self, root=ROOT, runner=None):
        self.root = Path(root).resolve()
        self.runner = runner or subprocess.run
        self.envfile = self.root / 'deploy/compose/.env.r4-verify'
        self.dc = ['docker', 'compose', '--env-file', str(self.envfile), '-p', PROJECT,
                   '--project-directory', str(self.root / 'deploy/compose'),
                   '-f', str(self.root / 'deploy/compose/docker-compose.r4-verify.yml')]
        self.combined = self.dc + ['-f', str(self.root / 'deploy/compose/docker-compose.rocketmq-verify.yml'),
                                  '--profile', 'order-mq-worker', '--profile', 'tools',
                                  '--profile', 'task3-diagnostic', '--profile', 'task4b-diagnostic',
                                  '--profile', 'task9b1-promotion']
        self.services = {}

    def command(self, args, input=None):
        # Capture BOTH streams: compose config/inspect can contain credentials.
        # Never interpolate command output or argv into an exception or log.
        try:
            result = self.runner(args, input=input, text=True, capture_output=True,
                                 cwd=self.root, timeout=1200)
        except (OSError, subprocess.SubprocessError):
            raise GuardError('private command unavailable or timed out') from None
        if result.returncode:
            raise GuardError('private command failed; exit=' + str(result.returncode))
        return result.stdout

    def json_command(self, args):
        try:
            return json.loads(self.command(args))
        except (ValueError, TypeError):
            raise GuardError('invalid private inspection response') from None

    def sql(self, query):
        return self.command(['docker', 'exec', '-i', self.services['mysql']['Id'], 'sh', '-c',
                             'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" exec mysql -uroot --default-character-set=utf8mb4 -N -B'],
                            input=query + ';\n').strip()

    def verify_owner(self, require_mq=False):
        try:
            mode = self.envfile.lstat().st_mode
        except OSError:
            raise GuardError('private env absent') from None
        if not stat.S_ISREG(mode) or stat.S_IMODE(mode) != 0o600:
            raise GuardError('private env must be a regular 0600 file')
        self.command(['git', 'check-ignore', '-q', '--', str(self.envfile)])
        ids = self.command(['docker', 'ps', '-aq', '--filter', 'label=com.docker.compose.project=' + PROJECT]).split()
        if not ids:
            raise GuardError('private project absent; refusing implicit creation')
        containers = self.json_command(['docker', 'inspect', *ids])
        if len(containers) != len(ids):
            raise GuardError('incomplete private container inspection')
        self.services = {}
        for container in containers:
            labels = container.get('Config', {}).get('Labels') or {}
            if (labels.get('r4.verification.owner') != OWNER
                    or labels.get('com.docker.compose.project') != PROJECT
                    or labels.get('com.docker.compose.project.working_dir') != str(self.root / 'deploy/compose')):
                raise GuardError('private container ownership mismatch')
            service = labels.get('com.docker.compose.service')
            if not service or service in self.services:
                raise GuardError('missing or duplicate private service')
            self.services[service] = container
        names = self.command(['docker', 'volume', 'ls', '-q', '--filter', 'label=com.docker.compose.project=' + PROJECT]).split()
        if not names:
            raise GuardError('private volumes absent')
        volumes = self.json_command(['docker', 'volume', 'inspect', *names])
        owned_volumes = {}
        for volume in volumes:
            labels = volume.get('Labels') or {}
            if labels.get('r4.verification.owner') != OWNER or labels.get('com.docker.compose.project') != PROJECT:
                raise GuardError('private volume ownership mismatch')
            owned_volumes[volume['Name']] = labels.get('com.docker.compose.volume')
        required = set(DATA_VOLUMES) if require_mq else {'mysql', 'redis', 'kafka'}
        if not required.issubset(self.services):
            raise GuardError('required owned infra absent')
        for service in required:
            container = self.services[service]
            state = container.get('State', {})
            if not state.get('Running') or state.get('Health', {}).get('Status') != 'healthy':
                raise GuardError('owned infra not healthy')
        for service, container in self.services.items():
            if service in DATA_VOLUMES:
                volume, target = DATA_VOLUMES[service]
                mounts = [m for m in container.get('Mounts', []) if m.get('Destination') == target]
                if (len(mounts) != 1 or mounts[0].get('Type') != 'volume'
                        or owned_volumes.get(mounts[0].get('Name')) != volume):
                    raise GuardError('owned data volume mismatch')
            if service in PORTS:
                port, host = PORTS[service]
                bindings = container.get('NetworkSettings', {}).get('Ports', {}).get(port)
                if bindings != [{'HostIp': '127.0.0.1', 'HostPort': host}]:
                    raise GuardError('private loopback port mismatch')
        if self.sql("SELECT owner FROM ai_gateway.r4_verification_ownership WHERE project='my-market-r4-verify'") != OWNER:
            raise GuardError('SQL ownership marker mismatch')
        marker = self.command(['docker', 'exec', self.services['redis']['Id'], 'redis-cli', '--raw',
                               'GET', 'r4:verification:owner']).strip()
        if marker != OWNER:
            raise GuardError('Redis ownership marker mismatch')

    def verify_deploy_config(self):
        services = self.json_command(self.combined + ['config', '--format', 'json']).get('services', {})
        tags = set()
        for service in APP_SERVICES + ('seckillctl',) + INIT_SERVICES:
            config = services.get(service, {})
            if config.get('labels', {}).get('r4.verification.owner') != OWNER:
                raise GuardError('deployment config ownership mismatch')
            if service in INIT_SERVICES:
                continue
            image = config.get('image', '')
            prefix = 'my-market-r4-verify/' + service + ':'
            tag = image[len(prefix):] if image.startswith(prefix) else ''
            if not re.fullmatch(r'[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}', tag) or tag in ('latest', '020a775-task9'):
                raise GuardError('explicit current-source private image tag required')
            tags.add(tag)
        if len(tags) != 1:
            raise GuardError('private app images must share one reviewed-source tag')
        for service, values in DEPLOY_ENV.items():
            env = services[service].get('environment', {})
            if any(str(env.get(key, '')).lower() != value for key, value in values.items()):
                raise GuardError('explicit private managed runtime configuration required')
        bff = services['mall-bff'].get('environment', {})
        if bff.get('MALL_ADMIN_ORIGIN') != 'http://127.0.0.1:28090' or len(bff.get('MALL_ADMIN_CSRF_SECRET') or '') < 32:
            raise GuardError('private admin origin and CSRF configuration required')

    def execute(self, action='check'):
        if action not in ('check', 'apply', 'deploy'):
            raise ValueError('unknown private action')
        self.verify_owner(require_mq=action == 'deploy')
        if action == 'apply':
            # The shell repeats the ownership guard, then uses its unchanged full
            # canonical layout validators before each additive DDL transition.
            self.command(['bash', str(self.root / 'scripts/schema-apply.sh'), '--private'])
        elif action == 'deploy':
            self.verify_deploy_config()
            if self.sql("SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market'") != '22':
                raise GuardError('reviewed schema apply must finish before app deployment')
            self.command(self.combined + ['build', *APP_SERVICES, 'seckillctl'])
            for service in INIT_SERVICES:
                self.command(self.combined + ['up', '--no-deps', '--no-build', '--pull', 'never',
                                             '--abort-on-container-exit', '--exit-code-from', service, service])
            # No dependency traversal: never recreate billing, gateway or infra.
            for group in (('mall-goods',), ('mall-order', 'mall-seckill'),
                          ('mall-order-worker', 'mall-seckill-consumer'), ('mall-bff',)):
                self.command(self.combined + ['up', '-d', '--no-deps', '--no-build', '--pull', 'never',
                                             '--wait', '--wait-timeout', '120', *group])


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_mutually_exclusive_group()
    actions.add_argument('--apply', action='store_true', help='later explicit owned additive schema apply')
    actions.add_argument('--deploy', action='store_true', help='later explicit selective owned app build and deployment')
    args = parser.parse_args(argv)
    action = 'apply' if args.apply else 'deploy' if args.deploy else 'check'
    try:
        PrivateDeployment().execute(action)
    except (GuardError, KeyError, TypeError):
        print('PRIVATE R4: blocked; ownership/configuration or command check failed')
        return 1
    print('PRIVATE R4: ' + action + ' completed')
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
