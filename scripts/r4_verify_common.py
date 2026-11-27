#!/usr/bin/env python3
"""Private verification primitives. Never print auth/session or control secrets."""
import json,pathlib,subprocess,time,urllib.request,urllib.error
ROOT=pathlib.Path(__file__).resolve().parent.parent
PROJECT='my-market-r4-verify'
OWNER='task9-020a775-r4-seckill'
class Private:
 def __init__(self):
  self.env={}
  p=ROOT/'deploy/compose/.env.r4-verify'
  if p.stat().st_mode&0o777!=0o600: raise RuntimeError('env not owner-only')
  for line in p.read_text().splitlines():
   if '=' in line:
    k,v=line.split('=',1);self.env[k]=v
  self.dc=['docker','compose','--env-file',str(p),'-p',PROJECT,'-f',str(ROOT/'deploy/compose/docker-compose.r4-verify.yml')]
  ids=subprocess.check_output(['docker','ps','-aq','--filter','label=com.docker.compose.project='+PROJECT],text=True).split()
  if not ids: raise RuntimeError('private project absent')
  for id in ids:
   labels=json.loads(subprocess.check_output(['docker','inspect',id],text=True))[0]['Config']['Labels']
   if labels.get('r4.verification.owner')!=OWNER or labels.get('com.docker.compose.project.working_dir')!=str(ROOT/'deploy/compose'): raise RuntimeError('ownership mismatch')
  if self.sql("SELECT owner FROM ai_gateway.r4_verification_ownership WHERE project='my-market-r4-verify'").strip()!=OWNER: raise RuntimeError('SQL marker mismatch')
  if self.redis('GET','r4:verification:owner').strip()!=OWNER: raise RuntimeError('Redis marker mismatch')
  port=int(self.env.get('R4_BFF_PORT','28090'))
  if not 20000<=port<=65535 or port==29092:raise RuntimeError('refuse non-private BFF port')
  self.base='http://127.0.0.1:'+str(port)
 def command(self,args,input=None,ok=(0,)):
  p=subprocess.run(self.dc+args,input=input,text=True,capture_output=True)
  if p.stderr:print(p.stderr,end='',flush=True)
  if p.returncode not in ok: raise RuntimeError('private command failed: '+str(args[:3])+' exit='+str(p.returncode))
  # Full command output for non-secret operations is emitted by higher-level
  # helpers; preserve every raw exit here. Never serialize env or auth payloads.
  print('PRIVATE_COMMAND_EXIT='+str(p.returncode)+' operation='+str(args[:3]),flush=True)
  return p.returncode,p.stdout
 def sql(self,q):
  _,out=self.command(['exec','-T','mysql','sh','-c','MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysql -uroot --default-character-set=utf8mb4 -N -B market'],q+';\n')
  print('SQL_EXIT=0',flush=True)
  return out
 def redis(self,*args):return self.command(['exec','-T','redis','redis-cli','--raw']+list(args))[1]
 def ctl(self,*args,ok=(0,)):
  rc,out=self.command(['run','--rm','--no-deps','seckillctl']+list(args),ok=ok)
  body=json.loads(out);print('seckillctl',args,'exit',rc,json.dumps(body,ensure_ascii=False));return rc,body
 def http(self,method,path,token='',body=None,expected=200,code=None,headers=None,quiet=False):
  data=None if body is None else json.dumps(body,separators=(',',':')).encode()
  hdr={'Content-Type':'application/json'}
  if token:hdr['Authorization']='Bearer '+token
  if headers:hdr.update(headers)
  req=urllib.request.Request(self.base+'/api/v1'+path,data=data,headers=hdr,method=method)
  try:r=urllib.request.urlopen(req,timeout=15)
  except urllib.error.HTTPError as e:r=e
  with r:status=r.status;b=json.load(r)
  if status!=expected or (code is not None and b.get('code')!=code):raise RuntimeError('HTTP '+path+' got '+str(status)+' '+str({k:v for k,v in b.items() if k not in ('token','session_token')}))
  if not quiet:print(method,path,status,json.dumps({k:v for k,v in b.items() if k not in ('token','session_token')},ensure_ascii=False))
  return b
 def poll(self,fn,predicate,timeout=90):
  # 30s cadence with bounded attempts, including explicit terminal failures.
  end=time.monotonic()+timeout
  while True:
   b=fn()
   if predicate(b):return b
   if isinstance(b,dict) and b.get('status') in ('cancelled','refunded','closed','timeout'):
    raise RuntimeError('unexpected terminal async state '+b['status'])
   if time.monotonic()>=end:raise RuntimeError('bounded async poll deadline reached')
   time.sleep(30)
 def activity(self,run,purpose,goods,stock,start=-1,end=120):
  if not run.startswith('r4'):raise RuntimeError('run prefix required')
  q=f"INSERT INTO market.seckill_activities(goods_id,seckill_price_cent,total_stock,start_at,end_at,status) VALUES({int(goods)},100,{int(stock)},DATE_ADD(NOW(3),INTERVAL {int(start)} MINUTE),DATE_ADD(NOW(3),INTERVAL {int(end)} MINUTE),1); SET @id=LAST_INSERT_ID(); INSERT INTO ai_gateway.r4_owned_activities VALUES(@id,'{OWNER}','{purpose}','{run}'); SELECT @id"
  id=int(self.sql(q).strip());print('owned activity',purpose,id);self.ctl('warmup','-activity='+str(id));return id
 def age(self,voucher,authority=False):
  if len(voucher)!=21 or not voucher[1:].isdigit():raise RuntimeError('voucher format')
  table='mall_orders' if authority else 'seckill_orders';key='order_no' if authority else 'voucher_no'
  self.sql(f"UPDATE market.{table} SET created_at=DATE_SUB(NOW(3),INTERVAL 16 MINUTE) WHERE {key}='{voucher}' AND tenant_id IN (SELECT tenant_id FROM ai_gateway.portal_users WHERE username LIKE '{self.run}-%')")
  print('aged owned',table,voucher)
 def snapshot(self,ids):
  csv=','.join(str(int(i)) for i in ids)
  if csv=='':return ''
  sql=f"SELECT a.id,a.total_stock,a.sold_stock,COUNT(s.id),COUNT(DISTINCT s.tenant_id) FROM market.seckill_activities a LEFT JOIN market.seckill_orders s ON s.activity_id=a.id WHERE a.id IN ({csv}) GROUP BY a.id; SELECT s.voucher_no,s.status,o.status,o.kind FROM market.seckill_orders s LEFT JOIN market.mall_orders o ON s.voucher_no=o.order_no WHERE s.activity_id IN ({csv}); SELECT b.voucher_no,b.kind,b.status,b.retry_count FROM market.seckill_outbox b JOIN market.seckill_orders s ON s.voucher_no=b.voucher_no WHERE s.activity_id IN ({csv})"
  out=self.sql(sql);print('RAW SQL:',sql,'\n'+out);return out
 def cleanup(self,ids,users):
  # Callers must already have drained consumer/outbox; exact owned IDs only.
  for id in ids:
   if self.redis('HLEN',f'seckill:pending:{id}').strip()!='0':raise RuntimeError('refuse cleanup of pending reservations')
   if self.sql(f"SELECT COUNT(*) FROM market.seckill_outbox b JOIN market.seckill_orders s ON s.voucher_no=b.voucher_no WHERE s.activity_id={int(id)} AND b.status<>2").strip()!='0':raise RuntimeError('refuse cleanup of unfinished outbox')
   if self.sql(f"SELECT owner FROM ai_gateway.r4_owned_activities WHERE activity_id={int(id)}").strip()!=OWNER:raise RuntimeError('refuse unowned cleanup')
   for table,key in [('fulfillment_tasks','order_no'),('payment_records','order_no'),('mall_order_items','order_no'),('mall_orders','order_no'),('seckill_outbox','voucher_no')]:
    self.sql(f"DELETE t FROM market.{table} t JOIN market.seckill_orders s ON t.{key}=s.voucher_no WHERE s.activity_id={int(id)}")
   self.sql(f"DELETE FROM market.seckill_orders WHERE activity_id={int(id)}")
   self.ctl('end','-activity='+str(id))
   self.sql(f"DELETE FROM market.seckill_activities WHERE id={int(id)};DELETE FROM ai_gateway.r4_owned_activities WHERE activity_id={int(id)}")
   self.redis('DEL',*[f'seckill:{k}:{id}' for k in ['stock','buyer','meta','pending','pending_tries','restocked','closed']])
  for user,tenant,name,key,session,keyhash in users:
   if not name.startswith(self.run+'-'):raise RuntimeError('refuse unowned user cleanup')
   self.sql(f"DELETE FROM ai_gateway.portal_sessions WHERE id={session} AND user_id={user} AND api_key_id={key};DELETE FROM ai_gateway.api_keys WHERE id={key} AND tenant_id={tenant} AND name='__browser_session';DELETE FROM ai_gateway.portal_users WHERE id={user} AND tenant_id={tenant} AND username='{name}';DELETE FROM ai_gateway.topups WHERE tenant_id={tenant};DELETE FROM ai_gateway.tenants WHERE id={tenant} AND name='account:{name}'")
   self.redis('DEL',f'mall:rl:tenant:{tenant}',f'seckill:tb:{{{tenant}}}',f'billing:balance:{tenant}',f'billing:lock:{tenant}',f'billing:auth:v1:{keyhash}',f'billing:auth:revision:{keyhash}')
  print('owned smoke fixtures cleaned')
