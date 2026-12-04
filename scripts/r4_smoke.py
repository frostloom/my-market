#!/usr/bin/env python3
"""Actual Task9 HTTP/payment/timeout/recovery smoke against private project only."""
from r4_verify_common import Private
import hashlib,hmac,json,secrets,time

def main():
 p=Private();p.run='r4smoke-'+secrets.token_hex(6);users=[];tokens=[];activities=[];stopped=False
 try:
  for suffix in ['a','b','c']:
   name=p.run+'-'+suffix
   b=p.http('POST','/auth/register',body={'username':name,'password':secrets.token_hex(16)},expected=200,quiet=True)
   token=b['session_token'];tokens.append(token)
   row=p.sql(f"SELECT u.id,u.tenant_id,k.id,s.id,k.key_hash FROM ai_gateway.portal_users u JOIN ai_gateway.api_keys k ON k.tenant_id=u.tenant_id JOIN ai_gateway.portal_sessions s ON s.user_id=u.id AND s.api_key_id=k.id WHERE u.username='{name}' AND k.name='__browser_session'").split();users.append((int(row[0]),int(row[1]),name,int(row[2]),int(row[3]),row[4]))
   print('registered owned buyer',suffix,'user',row[0],'tenant',row[1])
  a,b,c=tokens
  # Internal seckill idempotency namespace is not available to ordinary orders,
  # including case variants under the case-insensitive MySQL unique collation.
  for prefix in ['seckill:', 'SECKILL:', 'séckill:', 'séckill:']:
   # urllib/http.client encodes header strings as Latin-1. Supply UTF-8 bytes
   # explicitly so Go receives the same valid Unicode key as the gRPC contract.
   wire_key=(prefix+'delivery-owned').encode('utf-8')
   p.http('POST','/orders',c,body={'kind':'recharge','goods_id':202},headers={'Idempotency-Key':wire_key},expected=400,code='MALL_10005')
  print('ordinary orders reject reserved seckill idempotency prefix')
  smoke=p.activity(p.run,'smoke',113,2);future=p.activity(p.run,'future',113,5,60,180);activities.extend([smoke,future])
  p.http('GET','/seckill/activities',a)
  p.http('POST',f'/seckill/{smoke}/buy',expected=401,code='MALL_10001')
  p.http('POST','/seckill/not-an-id/buy',c,expected=400,code='MALL_10005')
  va=p.http('POST',f'/seckill/{smoke}/buy',a,expected=202)['voucher']
  p.http('POST',f'/seckill/{smoke}/buy',a,expected=409,code='MALL_40003')
  vb=p.http('POST',f'/seckill/{smoke}/buy',b,expected=202)['voucher']
  p.http('POST',f'/seckill/{smoke}/buy',c,expected=409,code='MALL_40002')
  for i in range(3):p.http('POST',f'/seckill/{smoke}/buy',a,expected=409,code='MALL_40003')
  p.http('POST',f'/seckill/{smoke}/buy',a,expected=429,code='MALL_40004')
  p.http('POST',f'/seckill/{future}/buy',c,expected=409,code='MALL_40001')
  for voucher,tok in [(va,a),(vb,b)]:
   p.poll(lambda:p.http('GET','/seckill/orders/'+voucher,tok),lambda x:x['status']=='pending_payment')
   p.poll(lambda:p.sql(f"SELECT COUNT(*) FROM market.mall_orders WHERE order_no='{voucher}'").strip(),lambda x:x=='1')
  p.http('GET','/seckill/orders/'+va,b,expected=404,code='MALL_40005')
  _,status=p.ctl('status','-activity='+str(smoke));assert status['remain']==0,status
  # General ship and recharge credit must actually fulfill via existing signed callback.
  p.http('POST','/orders/'+va+'/pay',a);p.http('POST','/orders/'+va+'/pay',a)
  p.poll(lambda:p.http('GET','/orders/'+va,a),lambda x:x['status']=='fulfilled')
  recharge=p.activity(p.run,'recharge',202,1);activities.append(recharge)
  vr=p.http('POST',f'/seckill/{recharge}/buy',c,expected=202)['voucher']
  p.poll(lambda:p.http('GET','/seckill/orders/'+vr,c),lambda x:x['status']=='pending_payment')
  p.poll(lambda:p.sql(f"SELECT COUNT(*) FROM market.mall_orders WHERE order_no='{vr}'").strip(),lambda x:x=='1')
  p.http('POST','/orders/'+vr+'/pay',c);p.http('POST','/orders/'+vr+'/pay',c)
  p.poll(lambda:p.http('GET','/orders/'+vr,c),lambda x:x['status']=='fulfilled')
  raw=p.sql(f"SELECT COUNT(*),SUM(amount) FROM ai_gateway.topups WHERE ref_type='mall' AND ref_id='{vr}:1'").split();assert raw==['1','5300'],raw
  print('credit fulfillment topups_count=1 total=5300')
  for voucher in [va,vr]:
   assert p.sql(f"SELECT COUNT(*),MIN(status),MIN(signature_verified) FROM market.payment_records WHERE order_no='{voucher}'").split()==['1','2','1']
  print('general/recharge repeated pay: signed payment=1 each')
  p.poll(lambda:p.http('GET','/seckill/orders/'+va,a),lambda x:x['status']=='fulfilled')
  p.poll(lambda:p.http('GET','/seckill/orders/'+vr,c),lambda x:x['status']=='fulfilled')
  # A fulfilled seckill refund must continue to converge the voucher projection.
  # Refund keeps the activity sold count and lifetime buyer marker; only timeout
  # restocks seckill inventory. Verify both public lookup paths after refund.
  p.http('POST','/orders/'+va+'/refund',a)
  assert p.http('GET','/orders/'+va,a)['status']=='refunded'
  p.poll(lambda:p.http('GET','/seckill/orders/'+va,a),lambda x:x['status']=='cancelled')
  recovered=p.http('GET',f'/seckill/{smoke}/reservation',a)
  assert recovered['voucher']==va and recovered['status']=='cancelled' and recovered['order_no']==va,recovered
  assert p.redis('GET',f'seckill:stock:{smoke}').strip()=='0'
  assert p.sql(f'SELECT sold_stock FROM market.seckill_activities WHERE id={smoke}').strip()=='2'
  print('fulfilled refund converged voucher; seckill inventory not restocked')
  # Repeated identical Kafka message; live consumer deduplicates without new order/counter.
  payload=p.sql(f"SELECT payload FROM market.seckill_outbox WHERE voucher_no='{va}' AND kind=1").strip()
  p.command(['exec','-T','kafka','/opt/kafka/bin/kafka-console-producer.sh','--bootstrap-server','kafka:9092','--topic','seckill.orders'],payload+'\n')
  time.sleep(30)
  assert p.sql(f"SELECT COUNT(*) FROM market.seckill_orders WHERE voucher_no='{va}'").strip()=='1'
  assert p.sql(f"SELECT sold_stock FROM market.seckill_activities WHERE id={smoke}").strip()=='2'
  print('identical Kafka replay: ticket=1 counter=2')
  # Separate owned expiry fixture; ticket age does not define authority deadline.
  expiry=p.activity(p.run,'expiry',113,1);activities.append(expiry)
  ve=p.http('POST',f'/seckill/{expiry}/buy',b,expected=202)['voucher']
  p.poll(lambda:p.http('GET','/seckill/orders/'+ve,b),lambda x:x['status']=='pending_payment')
  p.poll(lambda:p.sql(f"SELECT COUNT(*) FROM market.mall_orders WHERE order_no='{ve}'").strip(),lambda x:x=='1')
  p.age(ve)
  time.sleep(65)
  assert p.http('GET','/orders/'+ve,b)['status']=='created'
  assert p.redis('GET',f'seckill:stock:{expiry}').strip()=='0'
  print('aged ticket alone: authority created, no early restock')
  p.age(ve,authority=True)
  p.poll(lambda:p.http('GET','/seckill/orders/'+ve,b),lambda x:x['status']=='timeout',timeout=130)
  p.poll(lambda:p.redis('GET',f'seckill:stock:{expiry}').strip(),lambda x:x=='1')
  p.http('POST',f'/seckill/{expiry}/buy',b,expected=409,code='MALL_40003')
  print('buyer lifetime marker retained after timeout')
  # Actual signed late provider callback: authority remains closed, refund record appears.
  cb={'order_no':ve,'provider':'mock','provider_trade_no':p.run+'-late','paid':True,'amount_cent':100,'tenant_id':users[1][1]}
  raw=json.dumps(cb,separators=(',',':')).encode();sig=hmac.new(p.env['PAY_CALLBACK_SECRET'].encode(),raw,hashlib.sha256).hexdigest()
  p.http('POST','/payments/callback',body=cb,headers={'X-Signature':sig})
  p.http('POST','/payments/callback',body=cb,headers={'X-Signature':sig})
  assert p.http('GET','/orders/'+ve,b)['status']=='closed'
  assert p.sql(f"SELECT COUNT(*),MIN(status) FROM market.payment_records WHERE order_no='{ve}' AND provider_trade_no='{p.run}-late'").split()==['1','4']
  assert p.redis('GET',f'seckill:stock:{expiry}').strip()=='1'
  # Restore ticket snapshot timestamp after accelerated owned-row deadline test.
  p.sql(f"UPDATE market.seckill_orders s JOIN market.seckill_outbox b ON b.voucher_no=s.voucher_no AND b.kind=1 SET s.created_at=FROM_UNIXTIME(JSON_EXTRACT(b.payload,'$.created_ms')/1000) WHERE s.voucher_no='{ve}'")
  print('late callback refunded exactly once; restock remains 1; snapshot timestamp restored')
  # Stop ONLY private consumer. Pending stays durable; reconcile reads don't mutate.
  recovery=p.activity(p.run,'recovery',113,1);activities.append(recovery)
  p.command(['stop','mall-seckill-consumer']);stopped=True
  vq=p.http('POST',f'/seckill/{recovery}/buy',c,expected=202)['voucher']
  pending_body=p.http('GET','/seckill/orders/'+vq,c)
  assert pending_body['status']=='queued' and pending_body['order_no']=='',pending_body
  # Model a client that lost the original buy reply: only activity and its own
  # authenticated session are known. It must recover the exact queued voucher.
  recovered=p.http('GET',f'/seckill/{recovery}/reservation',c)
  assert recovered['voucher']==vq and recovered['status']=='queued' and recovered['order_no']=='',recovered
  p.http('GET',f'/seckill/{recovery}/reservation?tenant_id={users[2][1]}',b,expected=404,code='MALL_40005')
  print('lost buy reply recovered by activity and authenticated buyer; cross-tenant hidden')
  assert p.redis('HLEN',f'seckill:pending:{recovery}').strip()=='1'
  # Closing must not remove a reservation that has not handed off to SQL yet.
  p.command(['run','--rm','--no-deps','seckillctl','end','-activity='+str(recovery)],ok=(2,))
  assert p.redis('GET',f'seckill:stock:{recovery}').strip()=='0'
  assert p.redis('HGET',f'seckill:buyer:{recovery}',str(users[2][1])).strip()==vq
  assert p.redis('HGET',f'seckill:meta:{recovery}','status').strip()=='2'
  print('End refused pending handoff without deleting reservation or leaving gate closed')
  before=p.redis('HGETALL',f'seckill:pending:{recovery}')
  sql_before=p.snapshot(activities)
  rc,diffs=p.ctl('reconcile',ok=(0,1));assert all(d['kind'] in ['create_pending'] for d in diffs),diffs
  rc,stale=p.command(['run','--rm','--no-deps','-e','SECKILL_RECONCILE_STALE=1ms','seckillctl','reconcile'],ok=(1,))
  print('stale reconcile raw exit',rc,'output',stale)
  assert any(d['kind']=='stale_pending' for d in json.loads(stale))
  assert before==p.redis('HGETALL',f'seckill:pending:{recovery}')
  assert sql_before==p.snapshot(activities)
  print('stale inflight reconciliation read-only; durable pending retained')
  p.command(['start','mall-seckill-consumer']);stopped=False
  p.poll(lambda:p.http('GET','/seckill/orders/'+vq,c),lambda x:x['status']=='pending_payment',timeout=130)
  p.poll(lambda:p.sql(f"SELECT COUNT(*) FROM market.mall_orders WHERE order_no='{vq}'").strip(),lambda x:x=='1')
  recovered=p.http('GET',f'/seckill/{recovery}/reservation',c)
  assert recovered['voucher']==vq and recovered['status']=='pending_payment' and recovered['order_no']==vq,recovered
  p.command(['run','--rm','--no-deps','seckillctl','end','-activity='+str(recovery)],ok=(2,))
  assert p.redis('EXISTS',f'seckill:stock:{recovery}').strip()=='1'
  assert p.redis('HGET',f'seckill:meta:{recovery}','status').strip()=='2'
  print('End refused live durable order after pending handoff; recovery keys retained')
  p.poll(lambda:p.ctl('reconcile',ok=(0,1)),lambda x:x[0]==0)
  p.snapshot(activities)
  assert p.sql("SELECT COUNT(*) FROM market.seckill_outbox WHERE status=3").strip()=='0'
  print('SMOKE R4 assertions complete; cleanup follows')
 finally:
  if stopped:p.command(['start','mall-seckill-consumer'])
  # Cleanup only once consumer drained; failures preserve evidence rather than force deletion.
  p.poll(lambda:p.ctl('reconcile',ok=(0,1)),lambda x:x[0]==0,timeout=130)
  p.cleanup(activities,users)
 print('SMOKE R4: PASS')
if __name__=='__main__':main()
