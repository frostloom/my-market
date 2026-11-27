#!/usr/bin/env python3
"""Capture private runtime facts/SQL, never environment or secrets."""
from r4_verify_common import Private,PROJECT
import subprocess,json
p=Private()
ids=subprocess.check_output(['docker','ps','-aq','--filter','label=com.docker.compose.project='+PROJECT],text=True).split()
for id in ids:
 b=json.loads(subprocess.check_output(['docker','inspect',id],text=True))[0]
 print('CONTAINER',b['Name'],'image',b['Config']['Image'],'image_id',b['Image'],'state',b['State']['Status'],'health',b['State'].get('Health',{}).get('Status'),'restart_count',b['RestartCount'],'exit',b['State']['ExitCode'],'ports',b['NetworkSettings']['Ports'])
 for m in b['Mounts']:print('OWNED_MOUNT',m.get('Name'),m['Destination'])
print('FULL_SCHEMA_TABLES',p.sql("SELECT table_name FROM information_schema.tables WHERE table_schema='market' ORDER BY table_name"))
print('AUTH_LAYOUT',p.sql("SELECT table_name,column_name FROM information_schema.columns WHERE table_schema='ai_gateway' AND table_name IN ('portal_sessions','api_keys') ORDER BY table_name,ordinal_position"))
print('OWNED_ROWS_REMAIN',p.sql("SELECT COUNT(*) FROM ai_gateway.portal_users WHERE username LIKE 'r4load-%' OR username LIKE 'r4smoke-%';SELECT COUNT(*) FROM ai_gateway.r4_owned_activities;SELECT COUNT(*) FROM market.seckill_orders;SELECT COUNT(*) FROM market.mall_orders WHERE kind=3;SELECT COUNT(*) FROM market.seckill_outbox WHERE status=3"))
print('QUARANTINE_METRICS',p.command(['exec','-T','mall-seckill-consumer','wget','-q','-O-','http://127.0.0.1:9115/status'])[1])
p.ctl('reconcile',ok=(0,1))
for svc in ['mall-bff','mall-seckill','mall-seckill-consumer','mall-order']:
 print('PRIVATE_RUNTIME_LOG',svc)
 print(p.command(['logs','--no-color',svc])[1])
# Parent inspect is read-only and prints only timestamps/identity, never env.
for id in subprocess.check_output(['docker','ps','-q','--filter','label=com.docker.compose.project=my-market'],text=True).split():
 b=json.loads(subprocess.check_output(['docker','inspect',id],text=True))[0]
 print('PARENT_UNTOUCHED',b['Name'],'started',b['State']['StartedAt'],'image',b['Image'],'restart_count',b['RestartCount'])
