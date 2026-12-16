#!/usr/bin/env python3
"""Seed/run/SQL audit/cleanup a 10000 buyer burst; no silent workload downgrade."""
from r4_verify_common import Private,ROOT,PROJECT
import os,subprocess,sys,secrets
# Explicit opt-in only; preserve the baseline generator for controlled comparisons.
if sys.argv[1:] not in ([], ['--transport-prewarm']):
 raise SystemExit('supported option: --transport-prewarm')
transport_prewarm=bool(sys.argv[1:])
p=Private();run='r4seed-'+secrets.token_hex(8)
WORK=ROOT/'tmp-r4-verify'/'r4-load'
WORK.mkdir(parents=True,exist_ok=True)
# SQL seed requires fixed clock and own run. Call the tracked seed exactly.
seed="SET @r4_run='"+run+"';SET @r4_now=NOW(3);\n"+(ROOT/'scripts/seed-seckill.sql').read_text()
raw=p.sql(seed);print('seed SQL output:',raw,flush=True)
rows=[line.split('\t') for line in raw.strip().splitlines()];ids=[int(x[0]) for x in rows];activity=next(int(x[0]) for x in rows if x[1]=='stock100')
for id in ids:p.ctl('warmup','-activity='+str(id))
env=os.environ.copy();port=p.env.get('R4_SQL_PORT','23307');redis=p.env.get('R4_REDIS_PORT','26381')
env.update(PYTHONUNBUFFERED='1',CGO_ENABLED='0',R4_VERIFY_PROJECT=PROJECT,R4_VERIFY_DSN=f"root:{p.env['MYSQL_ROOT_PASSWORD']}@tcp(127.0.0.1:{port})/ai_gateway?charset=utf8mb4&parseTime=true",R4_SQL_PORT=port,R4_REDIS_ADDR=f'127.0.0.1:{redis}',R4_REDIS_PORT=redis,R4_BFF_PORT=p.env.get('R4_BFF_PORT','28090'))
report=WORK/('task-9-burst-'+run+'.json')
cmd=['go','run','./tools/seckill-loadtest','-provision','-verify','-base='+p.base,'-activity='+str(activity),'-buyers=10000','-concurrency=10000','-report='+str(report)]
if transport_prewarm:cmd.append('-transport-prewarm=true')
print('COMMAND',' '.join(cmd),flush=True)
print('PRIVATE CONTAINER RESOURCE SNAPSHOT',flush=True)
subprocess.run(['docker','stats','--no-stream','--format','{{.Name}} CPU={{.CPUPerc}} memory={{.MemUsage}}',*subprocess.check_output(['docker','ps','-q','--filter','label=com.docker.compose.project='+PROJECT],text=True).split()],check=True)
rc=subprocess.run(['/usr/bin/time','-l']+cmd,cwd=ROOT,env=env).returncode
print('RAW_LOAD_EXIT',rc,'report',report,flush=True)
# Full aggregate SQL even if HTTP gate fails. Leave activity/order evidence if
# consumer has not drained; never delete undelivered durable reservations.
p.snapshot(ids)
p.poll(lambda:p.ctl('reconcile',ok=(0,1)),lambda x:x[0]==0,timeout=150)
p.cleanup(ids,[])
print('RAW_RUN_EXIT',rc,flush=True)
sys.exit(rc)
