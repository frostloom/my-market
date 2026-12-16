#!/usr/bin/env python3
"""Task3 owned policy1 diagnostic bridge only, never full boot/live DB upgrade."""
import os,pathlib,subprocess,sys
ROOT=pathlib.Path(__file__).resolve().parent.parent
sys.path.insert(0,str(ROOT/'scripts'))
from r4_verify_common import Private,OWNER,PROJECT
WORK=ROOT/'tmp-r4-verify'/'rocketmq-bridge'
WORK.mkdir(parents=True,exist_ok=True)
p=Private()
# Private validates all project/owner labels and the SQL/Redis ownership markers.
# Scope one-shot Java admin to two NORMAL business resources; no original topics,
# existing apps/SQL/Redis restarts, volume cleanup or full-stack up.
cmd=p.dc+['-f',str(ROOT/'deploy/compose/docker-compose.rocketmq-verify.yml'),'run','--rm','--no-deps','rmq-seckill-init']
suffix=sys.argv[1] if len(sys.argv)>1 else ''
assert not suffix or suffix.replace('-', '').isalnum()
initlog=WORK/('task-3-real-init'+suffix+'.log')
with initlog.open('x') as out:
 rc=subprocess.run(cmd,cwd=ROOT,stdout=out,stderr=subprocess.STDOUT).returncode
 out.write('\nTASK3_REAL_INIT_EXIT='+str(rc)+'\n')
print('TASK3_REAL_INIT_EXIT='+str(rc),flush=True)
if rc:raise SystemExit(rc)
port=p.env.get('R4_SQL_PORT','23307');assert 20000<=int(port)<=65535
pw=p.env['MYSQL_ROOT_PASSWORD'];env=os.environ.copy()
env.update(CGO_ENABLED='0',TASK3_REAL_PROBE='1',SECKILL_TEST_MYSQL_DSN=f'root:{pw}@tcp(127.0.0.1:{port})/?charset=utf8mb4&parseTime=true',MALLMQ_VERIFY_ENDPOINT='127.0.0.1:28081',R4_VERIFICATION_OWNER=OWNER,R4_VERIFICATION_PROJECT=PROJECT)
for key in ('MALLMQ_ACCESS_KEY','MALLMQ_SECRET_KEY'):
 if key in p.env:env[key]=p.env[key]
log=WORK/('task-3-real-probe'+suffix+'.jsonlog')
with log.open('x') as out:
 rc=subprocess.run(['go','test','-count=1','-json','./services/mall-seckill/internal/consumer','-run','^TestTask3RealRocketMQDiagnosticBridge$','-timeout=3m'],cwd=ROOT,env=env,stdout=out,stderr=subprocess.STDOUT).returncode
 out.write('\nTASK3_REAL_PROBE_EXIT='+str(rc)+'\n')
print('TASK3_REAL_PROBE_EXIT='+str(rc),'evidence='+str(log),flush=True)
raise SystemExit(rc)
