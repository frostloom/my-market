#!/usr/bin/env python3
"""One relevant complete Task9 suite on twenty-two tables, with private SQL/Redis overrides."""
from r4_verify_common import Private,ROOT
import os,subprocess,sys
p=Private();assert p.sql("SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='market'").strip()=='22'
env=os.environ.copy();port=p.env.get('R4_SQL_PORT','23307');redis=p.env.get('R4_REDIS_PORT','26381')
pw=p.env['MYSQL_ROOT_PASSWORD']
env.update(CGO_ENABLED='0',MARKET_MYSQL_DSN=f'root:{pw}@tcp(127.0.0.1:{port})/market?charset=utf8mb4&parseTime=true&loc=Local',SECKILL_TEST_MYSQL_DSN=f'root:{pw}@tcp(127.0.0.1:{port})/?parseTime=true',R4_TEST_MYSQL_ADDR=f'127.0.0.1:{port}',R4_TEST_REDIS_ADDR=f'127.0.0.1:{redis}',R4_TEST_MYSQL_ROOT_PASSWORD=pw,R4_TEST_CONTROL_PLANE_TOKEN=p.env['CONTROL_PLANE_TOKEN'])
# Trace all exits independently; never use && to hide later suites.
commands=[['go','test','./services/mall-bff/','./tools/seckill-loadtest/','./tools/internal/r4verify/','-count=1','-v'],['go','test','./services/mall-seckill/...','./services/mall-order/','-count=1','-v'],['go','test','./pkg/importguard','-count=1','-v']]
failed=False
for i,cmd in enumerate(commands):
 print('COMMAND', ' '.join(cmd),flush=True)
 rc=subprocess.run(cmd,cwd=ROOT,env=env).returncode
 print('RAW_EXIT',i,rc,flush=True);failed|=rc!=0
sys.exit(1 if failed else 0)
