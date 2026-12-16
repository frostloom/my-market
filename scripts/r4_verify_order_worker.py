#!/usr/bin/env python3
"""Task4b: owned random SQL + standalone order API/worker + real private MQ."""
import json,os,pathlib,re,secrets,subprocess,sys,time
ROOT=pathlib.Path(__file__).resolve().parent.parent
sys.path.insert(0,str(ROOT/'scripts'))
from r4_verify_common import Private,OWNER,PROJECT
WORK=ROOT/'tmp-r4-verify'/'order-worker'
WORK.mkdir(parents=True,exist_ok=True)
suffix=sys.argv[1] if len(sys.argv)>1 else 'final'
assert re.fullmatch(r'[a-z0-9-]+',suffix)
p=Private() # owner labels, env0600, SQL/Redis markers, never prints credentials
runid=secrets.token_hex(16)
group='mall_order_worker_verify_'+runid
compose=['-f',str(ROOT/'deploy/compose/docker-compose.rocketmq-verify.yml')]

def rmq_admin(role,*args):
 # One-shot owned admin container; public MQAdminStartup surface only.
 return subprocess.run(p.dc+compose+['run','--rm','--no-deps','rmq-order-verify-init',role]+list(args),cwd=ROOT,capture_output=True,text=True)

def admin_capture(*args):
 # Read-only public admin reads inside the already running broker container.
 quoted=' '.join("'"+a.replace("'","'\\''")+"'" for a in args)
 out=p.command(['exec','-T','rmq-broker','sh','-c','JAVA_HOME=/opt/java/openjdk; "$JAVA_HOME/bin/java" -Xms128m -Xmx256m -XX:ActiveProcessorCount=2 -cp "/opt/rocketmq/conf:/opt/rocketmq/lib/*" org.apache.rocketmq.tools.command.MQAdminStartup '+quoted],ok=(0,1,2))
 return out[1]

def group_present(group):
 # Public reads only; never mutates any group/offset/topic. `consumerProgress
 # -g GROUP -t TOPIC` prints a row for any group name, so it cannot prove
 # absence; use config existence plus the global group listing (which only
 # includes groups that actually have stored offset progress).
 if 'groupName' in admin_capture('getConsumerConfig','-n','rmq-namesrv:9876','-g',group):
  return True,'group config exists'
 for line in admin_capture('consumerProgress','-n','rmq-namesrv:9876').splitlines():
  if line.startswith(group):
   return True,'stored offset progress'
 if 'ConsumerConnection' in admin_capture('consumerConnection','-n','rmq-namesrv:9876','-g',group):
  return True,'online client connection'
 return False,''

def group_offsets(group):
 # Returns {(topic,queue): {broker,broker_offset,consumer_offset}} from raw
 # broker reads, so init-time and post-run positions are located per queue.
 rows={}
 for topic in ('mall_order_work_v1','mall_order_deadlines_v1'):
  text=admin_capture('consumerProgress','-n','rmq-namesrv:9876','-g',group,'-t',topic)
  for line in text.splitlines():
   f=line.split()
   if len(f)>=5 and f[0]==topic:
    rows[topic+'/'+f[2]]={'topic':topic,'queue':int(f[2]),'broker':f[1],'broker_offset':int(f[3]),'consumer_offset':int(f[4])}
 return rows

def now_ms():
 return int(time.time()*1000)

ACK_LINE=re.compile(r'^(\d{4})/(\d\d)/(\d\d) (\d\d):(\d\d):(\d\d) order task ack_confirmed kind=(\S+) id=(\d+) generation=(\d+) brokerMessageID=(\S+) eventID=(\S+)$')
RUNLOG_NAME=re.compile(r'^task-42-process-([0-9a-f]{32})-([a-z0-9-]+)-(\d+)\.log$')
def verify_ack_index(index_path,work_root,runid,schema,group,probe_start_ms,probe_end_ms):
 # Independent, RUN-BOUND verification. Proven only if EVERY entry names a real
 # owned process log whose filename embeds THIS run's exact 32-hex ID, whose
 # creation time and every strict 'order task ack_confirmed' line fall inside
 # the launcher's OWN probe window [probe_start_ms,probe_end_ms], and whose
 # same-line kind/id/gen/eventID match exactly with a non-empty brokerMessageID.
 # The index's own started_ms/created_ms are cross-checked but never sufficient;
 # path prefix, mtime alone, or a repeated (id,generation) from a prior run are
 # never accepted. Never trusts test prose.
 import json as _json,datetime as _dt
 res={'source':'ack_index','proven':False,'reason':'','entries':0,'matched':0,
      'probe_start_ms':probe_start_ms,'probe_end_ms':probe_end_ms}
 if not (isinstance(probe_start_ms,int) and isinstance(probe_end_ms,int) and 0<probe_start_ms<probe_end_ms):
  res['reason']='invalid probe window';return res
 try:
  idx=_json.loads(pathlib.Path(index_path).read_text())
 except Exception as ex:
  res['reason']='index unreadable: '+type(ex).__name__;return res
 if idx.get('run_id')!=runid or idx.get('schema')!=schema or idx.get('group')!=group:
  res['reason']='index run/schema/group mismatch';return res
 # Index-declared times must lie inside the launcher window (bounded, meaningful).
 started=idx.get('started_ms');created=idx.get('created_ms')
 if not (isinstance(started,int) and isinstance(created,int)):
  res['reason']='index missing started_ms/created_ms';return res
 if not (probe_start_ms<=started<=probe_end_ms) or not (probe_start_ms<=created<=probe_end_ms):
  res['reason']='index times outside probe window';return res
 entries=idx.get('entries') or []
 if not entries:
  res['reason']='index has no entries';return res
 work=pathlib.Path(work_root).resolve()
 def ts_ms(y,mo,d,h,mi,s):
  # Strict UTC log timestamp, second precision, converted to epoch ms (UTC).
  return int(_dt.datetime(int(y),int(mo),int(d),int(h),int(mi),int(s),tzinfo=_dt.timezone.utc).timestamp()*1000)
 for e in entries:
  res['entries']+=1
  p=pathlib.Path(e.get('log_path',''))
  try:rp=p.resolve()
  except Exception:rp=p
  nm=RUNLOG_NAME.match(rp.name)
  if not rp.is_file() or work not in rp.parents or nm is None or nm.group(1)!=runid:
   res['reason']='log not a this-run owned process log: '+rp.name;return res
  st=rp.stat()
  if not (probe_start_ms<=st.st_mtime*1000<=probe_end_ms):
   res['reason']='log mtime outside probe window';return res
  off=int(e.get('start_byte',-1))
  data=rp.read_bytes()
  if off<0 or off>len(data):
   res['reason']='bad start offset';return res
  tail=data[off:].decode('utf-8','replace')
  hit=False
  for line in tail.splitlines():
   m=ACK_LINE.match(line.strip())
   if not m:continue
   if (m.group(7)==e.get('kind') and int(m.group(8))==int(e.get('id')) and int(m.group(9))==int(e.get('generation'))
       and m.group(11)==e.get('event_id') and m.group(10).strip()!=''):
    # Strict ACK timestamp must be inside the launcher window, allowing <=999ms
    # rounding because the log timestamp has whole-second precision.
    ack_ms=ts_ms(*m.group(1,2,3,4,5,6))
    if ack_ms<probe_start_ms-999 or ack_ms>probe_end_ms+999:
     res['reason']='ack timestamp outside probe window for '+str(e.get('stage'));return res
    hit=True;break
  if not hit:
   res['reason']='no strict in-window ack_confirmed line after offset for '+str(e.get('stage'));return res
  res['matched']+=1
 res['proven']=res['matched']==res['entries']
 return res

# Evidence log for absence/config/client/init and post-run offset reads, so the
# proof is persisted (not only launcher stdout). Redacts nothing secret: only
# group names, offsets and public admin output are written.
evidence_path=WORK/('task-431-verify-evidence-'+suffix+'.log')
def evidence(tag,text=''):
 line='['+str(now_ms())+'] '+tag+(' '+text if text else '')
 with evidence_path.open('a') as out:out.write(line.rstrip()+'\n')
 print(line,flush=True)

# 1) Prove the exact generated group is absent BEFORE creating it. A previous
#    run's group must never be reused or reset.
present,why=group_present(group)
evidence('ABSENCE_CHECK group='+group+' present='+str(present)+' reason='+why)
if present:
 evidence('ABSENCE_FAIL group='+group+' reason='+why);raise SystemExit(70)
evidence('ABSENCE_CONFIRMED group='+group+' getConsumerConfig=empty globalList=absent consumerConnection=no')
initlog=WORK/('task-431-real-verify-init-'+suffix+'.log')
with initlog.open('x') as out:
 rc=subprocess.run(p.dc+compose+['run','--rm','--no-deps','-e','TASK4B_VERIFY_GROUP='+group,'rmq-order-verify-init'],cwd=ROOT,stdout=out,stderr=subprocess.STDOUT).returncode
 out.write('\nTASK4B_VERIFY_GROUP_INIT_EXIT='+str(rc)+'\n')
evidence('INIT_EXIT group='+group+' rc='+str(rc)+' log='+initlog.name)
if rc:raise SystemExit(rc)
text=initlog.read_text()
stamp=re.search(r'^RMQ_VERIFY_GROUP_TIMESTAMP_MS=(\d+)$',text,re.M)
assert stamp,'verify group init did not record its timestamp'
stamp_ms=int(stamp.group(1))
assert abs(stamp_ms-now_ms())<600000,'stamp not from this run'
evidence('INIT_TIMESTAMP group='+group+' ms='+str(stamp_ms))
# Init-time reset position, per (topic,queue). This is the starting position the
# reset set, NOT proof of post-run delivery/ACK.
init_offsets=group_offsets(group)
evidence('INIT_OFFSETS '+json.dumps(init_offsets,sort_keys=True))
if set(k.split('/')[0] for k in init_offsets)!={'mall_order_work_v1','mall_order_deadlines_v1'} or any(v['consumer_offset']<0 for v in init_offsets.values()):
 evidence('INIT_OFFSETS_FAIL '+json.dumps(init_offsets,sort_keys=True));raise SystemExit(71)
name='market_rmq_worker_'+runid
assert re.fullmatch(r'market_rmq_worker_[0-9a-f]{32}',name)
port=p.env.get('R4_SQL_PORT','23307');assert 20000<=int(port)<=65535
text=(ROOT/'docs/spec/db-schema.sql').read_text()
for identifier in ('CREATE DATABASE IF NOT EXISTS `market`','USE `market`'):
 assert text.count(identifier)==1
 text=text.replace(identifier,identifier.replace('`market`','`'+name+'`'),1)
created=False;rc=1
# No-secret ownership/drain manifest: schema/group/runID/status/marker proof.
# Never records DSNs, passwords, tokens or message bodies.
manifest={'task':'4b','run_id':runid,'group':group,'group_timestamp_ms':stamp_ms,
 'init_offsets':init_offsets,'postrun_offsets':None,
 'schema':name,'owner':OWNER,'project':PROJECT,'status':'started','schema_marker':False,
 'orders':{},'outbox_pending':None,'outbox_failed':None,'outbox_delivered':None,
 'visible_ack':'unknown','future_pending':False,'pending_ack':True,
 'future_deadlines':[],'drain_not_before':None,'drain_not_after':None,
 'probe_exit':None,'evidence_log':evidence_path.name}
manifest_path=WORK/('task-433-real-probe-manifest-'+suffix+'.json')
def write_manifest(status):
 manifest['status']=status
 manifest_path.write_text(json.dumps(manifest,ensure_ascii=False,indent=1,sort_keys=True)+'\n')
try:
 created=True;p.sql(text)
 columns='id,type,category_id,name,subtitle,price_cent,orig_price_cent,face_value_cent,bonus_cent,image_url,detail,stock,limited,ref_plan_id,on_sale,created_at,updated_at'
 p.sql('INSERT INTO `'+name+'`.goods ('+columns+') SELECT '+columns+' FROM market.goods WHERE id BETWEEN 101 AND 140 OR id IN (201,202,203,301)')
 assert p.sql('SELECT COUNT(*) FROM `'+name+'`.goods').strip()=='44'
 # Use existing audit table as a launcher-owned run marker; no extra business
 # table or worker SQL/attestation RPC. Verify before passing probe authority.
 marker=f"INSERT INTO `{name}`.mall_task_audits(source,message_id,from_generation,to_generation,operator,reason,error,created_at) VALUES('task4b_verify','{runid}',0,0,'{OWNER}','{PROJECT}','',UNIX_TIMESTAMP(NOW(3))*1000)"
 p.sql(marker)
 assert p.sql(f"SELECT CONCAT(operator,':',reason) FROM `{name}`.mall_task_audits WHERE source='task4b_verify' AND message_id='{runid}'").strip()==OWNER+':'+PROJECT
 manifest['schema_marker']=True;write_manifest('schema_ready')
 env=os.environ.copy();env.update(CGO_ENABLED='0',TASK4B_VERIFY_GROUP=group,TASK4B_REAL_PROBE='1',TASK4B_SCHEMA=name,MARKET_MYSQL_DSN=f'root:{p.env["MYSQL_ROOT_PASSWORD"]}@tcp(127.0.0.1:{port})/{name}?charset=utf8mb4&parseTime=true&loc=Local',CONTROL_PLANE_TOKEN=p.env['CONTROL_PLANE_TOKEN'],MALLMQ_ENDPOINT='127.0.0.1:28081',MALLMQ_PLAINTEXT='true',R4_VERIFICATION_OWNER=OWNER,R4_VERIFICATION_PROJECT=PROJECT)
 for key in ('MALLMQ_ACCESS_KEY','MALLMQ_SECRET_KEY'):
  if key in p.env:env[key]=p.env[key]
 for target,binary in (('./services/mall-order','order-api'),('./services/mall-order/cmd/worker','order-worker')):
  rc=subprocess.run(['go','build','-o',str(WORK/'runtime'/binary),target],cwd=ROOT,env=env).returncode
  print('TASK4B_BUILD_EXIT='+str(rc)+' target='+target,flush=True)
  if rc:raise SystemExit(rc)
 log=WORK/('task-42-real-probe-'+suffix+'.jsonlog')
 ack_index=WORK/('task-433-ack-index-'+suffix+'.json')
 ack_env={**env,'TASK4B_RUN_ID':runid,'TASK4B_ACK_INDEX':str(ack_index),'TASK4B_WORK':str(WORK)}
 # The launcher records its OWN probe window (not the index's self-reported
 # time); the verifier later requires every ACK log/timestamp to fall inside it.
 probe_start_ms=now_ms()
 with log.open('x') as out:
  rc=subprocess.run(['go','test','-count=1','-json','./services/mall-order','-run','^TestTask4bRealIndependentWorker$','-timeout=4m'],cwd=ROOT,env=ack_env,stdout=out,stderr=subprocess.STDOUT).returncode
  out.write('\nTASK4B_REAL_PROBE_EXIT='+str(rc)+'\n')
 probe_end_ms=now_ms()
 manifest['probe_start_ms']=probe_start_ms;manifest['probe_end_ms']=probe_end_ms
 evidence('PROBE_WINDOW start=%d end=%d'%(probe_start_ms,probe_end_ms))
 print('TASK4B_REAL_PROBE_EXIT='+str(rc)+' evidence='+str(log),flush=True)
 evidence('PROBE_EXIT rc='+str(rc)+' log='+log.name)
 # Post-run offset read AFTER the probe and before any process/schema teardown.
 # This is the actual observed broker position, located per (topic,queue), with
 # the read time recorded; it is NOT the init-time reset position.
 manifest['postrun_offsets']=group_offsets(group)
 manifest['postrun_offsets_at_ms']=now_ms()
 evidence('POSTRUN_OFFSETS at='+str(manifest['postrun_offsets_at_ms'])+' '+json.dumps(manifest['postrun_offsets'],sort_keys=True))
 # Record exact order/task/event identities, ACK evidence and the natural drain
 # window for every order this owned schema created. Future DELAY rows are kept.
 try:
  rows=p.sql(f"SELECT order_no,kind,status,created_at,paid_at FROM `{name}`.mall_orders ORDER BY id").strip().splitlines()
  manifest['orders']={r.split('\t')[0]:{'kind':int(r.split('\t')[1]),'status':int(r.split('\t')[2]),'created_at':r.split('\t')[3],'paid_at':r.split('\t')[4] or None} for r in rows if r}
  # fulfillment_tasks.next_run_at is DATETIME(3); read it as epoch ms explicitly.
  tasks=p.sql(f"SELECT id,order_no,generation,status,CAST(UNIX_TIMESTAMP(next_run_at)*1000 AS SIGNED),execution_payload IS NOT NULL AND LENGTH(execution_payload)>0 FROM `{name}`.fulfillment_tasks ORDER BY id").strip().splitlines()
  manifest['fulfillment_tasks']=[{'id':int(t.split('\t')[0]),'order_no':t.split('\t')[1],'generation':int(t.split('\t')[2]),'status':int(t.split('\t')[3]),'next_run_at_ms':int(t.split('\t')[4]),'has_payload':t.split('\t')[5]=='1'} for t in tasks if t]
  deadlines=p.sql(f"SELECT id,order_no,due_at,status,generation FROM `{name}`.mall_deadline_tasks ORDER BY id").strip().splitlines()
  manifest['deadline_tasks']=[{'id':int(d.split('\t')[0]),'order_no':d.split('\t')[1],'due_at':int(d.split('\t')[2]),'status':int(d.split('\t')[3]),'generation':int(d.split('\t')[4])} for d in deadlines if d]
  events=p.sql(f"SELECT event_id,topic,status,deliver_at FROM `{name}`.mall_message_outbox ORDER BY id").strip().splitlines()
  manifest['outbox_events']=[{'event_id':e.split('\t')[0],'topic':e.split('\t')[1],'status':int(e.split('\t')[2]),'deliver_at':int(e.split('\t')[3])} for e in events if e]
  # Outbox status is 1=pending, 2=delivered, 3=failed (never 0). rc=0 or
  # delivered rows alone are NOT ACK evidence.
  counts={1:0,2:0,3:0}
  for e in manifest['outbox_events']:
   if e['status'] in counts:counts[e['status']]+=1
  manifest['outbox_pending']=counts[1];manifest['outbox_delivered']=counts[2];manifest['outbox_failed']=counts[3]
  # Future authoritative DELAY rows still not yet fired: recorded separately and
  # never claimed drained. pending_ack stays true while any exist.
  now=now_ms()
  manifest['future_deadlines']=[d for d in manifest['deadline_tasks'] if d['status']==1 and d['due_at']>now]
  manifest['future_pending']=bool(manifest['future_deadlines'])
  pending_deadlines=[d['due_at'] for d in manifest['deadline_tasks'] if d['status']==1]
  if pending_deadlines:
   manifest['drain_not_before']=min(pending_deadlines);manifest['drain_not_after']=max(pending_deadlines)+3600000
  # visible_ack comes ONLY from the metadata-only ACK index verified against the
  # actual owned worker process logs (strict same-line match at/after each
  # pre-publish offset). The go-test jsonlog, t.Log prose, the completion marker
  # and rc=0 are explicitly NOT evidence.
  ack=verify_ack_index(ack_index,str(WORK),runid,name,group,probe_start_ms,probe_end_ms) if rc==0 else {'proven':False,'reason':'probe rc!=0','entries':0,'matched':0}
  manifest['visible_ack']='proven' if ack['proven'] else 'unknown'
  manifest['visible_ack_evidence']=ack
  evidence('ACK_INDEX '+json.dumps(ack,sort_keys=True))
  # pending_ack is true when any authoritative work is still pending/unknown:
  # pending outbox rows, or future deadlines not yet observed as fired+ACKed.
  manifest['pending_ack']=manifest['outbox_pending']>0 or manifest['future_pending'] or manifest['visible_ack']!='proven'
  manifest['probe_exit']=rc
  evidence('MANIFEST_SUMMARY outbox_pending=%d outbox_failed=%d future_pending=%s visible_ack=%s pending_ack=%s'%(manifest['outbox_pending'],manifest['outbox_failed'],manifest['future_pending'],manifest['visible_ack'],manifest['pending_ack']))
 except Exception as ex:
  manifest['manifest_read_error']=type(ex).__name__+':'+str(ex)[:160]
  evidence('MANIFEST_READ_ERROR '+manifest['manifest_read_error'])
 write_manifest('success' if rc==0 else 'failed')
finally:
 if created:
  # Never erase original DELAY evidence to pretend a short probe drained30min.
  # Parent coordinates later cleanup after authoritative deadlines drain.
  print(('TASK4B_SUCCESS_EVIDENCE_SCHEMA_PRESERVED ' if rc==0 else 'TASK4B_FAILURE_SCHEMA_PRESERVED ')+name,flush=True)
  print('TASK4B_DRAIN_MANIFEST='+str(manifest_path),flush=True)
raise SystemExit(rc)
