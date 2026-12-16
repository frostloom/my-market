// Commerce layouts for the design viewer. In-memory examples only.
;(() => {
 const D = (name,html) => '<div class="tr-'+name+'">'+html+'</div>'
 const A = (id,label,cls='') => '<a href="#'+id+'" class="tr-'+cls+'">'+label+'</a>'
 const B = (action,label,cls='',attrs='') => '<button type="button" class="tr-'+cls+'" data-tr="'+action+'" '+attrs+'>'+label+'</button>'
 const money = v => '¥ '+v.toLocaleString('en-US',{minimumFractionDigits:2, maximumFractionDigits:2})
 const head = (name,en,extra='') => D('head','<h1>'+name+' <em>'+en+'</em></h1>'+extra)
 const page = (id,body) => Object.assign(pages[id],{mode:'wide',body:D('page',body)})
 const spread = (main,side) => D('spread',D('column',main)+D('side',side))
 const label = (a,b) => D('row','<span>'+a+'</span><span>'+b+'</span>')
 const actions = (...xs) => D('actions',xs.join(''))
 const moreLink = (id,label) => A(id,label+' '+icon('right',16),'link')
 const stamp = '<svg class="tr-stamp" viewBox="-52 -52 104 104" aria-hidden="true">'+Array.from({length:27},(_,i)=>'<ellipse rx="48" ry="19" transform="rotate('+i*180/27+')" stroke="currentColor" fill="none" stroke-width=".55"/>').join('')+'<text x="0" y="7" text-anchor="middle" fill="currentColor" font-family="Georgia" font-style="italic" font-size="24">M</text></svg>'
 const mark = (id) => '<div class="tr-badge">'+icon(id,19)+'</div>'
 const name = i=>i>8?'My Market AI':[1,4,7].includes(i)?'构造实验室':'山序器物'
 const sku = i=>['LT-028','HE-02','CU-220','NB-A5','KB-068','TB-02','ST-42','BS-09','GL-01','AI-100','AI-030'][i]
 const colors=['樱桃红','燕麦白','苔绿色']
 const choice=(i,c=0)=>!i?colors[c]+' · 28 cm':specs[i]
 const photo=(i,c=0)=>A(i===9?'credit':i===10?'membership':'product/'+i,pic(i,!i?'finish'+c:''),'photo')
 const lineItem=(i,n=1,c=0,place=0)=>D('product',photo(i,c)+D('copy','<small>'+sku(i)+'</small><strong>'+goods[i]+'</strong><span>'+choice(i,c).replace('青屿工作室',places[place].split('　')[0])+'</span>')+D('money',money(prices[i]*n)+'<small>× '+n+'</small>'))
 const fileHead=(title,extra='')=>D('fileHead','<h2>'+title+'</h2>'+extra)
 const info=(t,d)=>D('info','<b>'+t+'</b><small>'+d+'</small>')
 const notice=(t,d,type='shield')=>D('notice',icon(type,21)+info(t,d))
 const box=(headline,body,link='')=>D('box',fileHead(headline,link)+body)
 const delivery=['杭州市 西湖区　云栖路 16 号 2 幢 601','上海市 徐汇区　青川路 6 号 17 室']
 const places=['青屿工作室　·　WS-024','个人空间　·　WS-012']
 const progress=(which,s)=>D('flow',s.map((name,j)=>'<span class="'+(j<=which?'on':'')+'"><i>'+(j<which?icon('check',13):'0'+(j+1))+'</i>'+name+'</span>').join(''))
 const pathKey=['cart','checkout','payment','paid']
 const pathName=['购物车','确认订单','收银台','支付成功']
 const titles=['Shopping bag','Checkout','Payment','Receipt']
 const entry=(count=1,color=0)=>({count,color,checked:true})
 const basketState=(i,n,c)=>({
  items:i===undefined?{0:entry(),9:entry()}:{[i]:entry(Math.min(36,Math.max(1,Math.floor(+n||1))),colors[c]?+c:0)},
  addr:0,place:0,pay:0,use:true
 })
 let current=location.hash==='#flashPay'?basketState(0):basketState(),continuation=null
 const options=(key,active,arr)=>D('options',arr.map((item,j)=>B(key+' '+j, '<i></i>'+item,'option','aria-pressed="'+(active===j)+'"')).join(''))
 function rowItem(state,i,editable) {
   const item=state.items[i], digital=i>8
   const count=editable?D('count',B('qty '+i+' -1','−','mini','aria-label="减少数量" '+(item.count<=1?'disabled':''))+'<span>'+item.count+'</span>'+B('qty '+i+' 1','＋','mini','aria-label="增加数量" '+(item.count>=36?'disabled':''))):'<small>× '+item.count+'</small>'
   const controls=editable?actions(B('save '+i,icon('heart',15)+(item.saved?' 已收藏':' 收藏'),'plain'),B('remove '+i,'移除','plain')):''
   const itemLine=D('product',photo(i,item.color)+D('copy','<small>'+sku(i)+'</small><strong>'+goods[i]+'</strong><span>'+choice(i,item.color).replace('青屿工作室 · ','')+'</span>'+(editable&&!i?D('colors',colors.map((color,j)=>B('color '+j,'','swatch','aria-label="'+color+'" title="'+color+'" aria-pressed="'+(item.color===j)+'"')).join('')):controls))+D('money',money(item.count*prices[i])+count))
   const check=editable?B('toggle '+i,icon('check',13),'tick','aria-label="选择'+goods[i]+'" aria-pressed="'+item.checked+'"'):''
   const top=D('shop',check+A(digital?'digital':([1,4,7].includes(i)?'shop/1':'shop'),name(i)+'　›')+'<small>'+(digital?'数字权益':'实体商品')+'</small>')
   const destination=digital?D('ship',mark('layers')+info('发至 '+places[state.place].split('　')[0],'已授权　·　支付成功后自动入账')+B('place '+(1-state.place),'切换','plain')):D('ship',mark('box')+info('顺丰速运　·　免运费','杭州发货　·　预计 12 月 17 日送达')+(editable&&!i?controls:''))
   return D('item'+(item.checked?'':' off'),top+itemLine+destination)
 }
 function summary(state,k,ids,total,discount,flash){
   const saved=discount&&state.use?discount:0
   const count=ids.reduce((n,i)=>n+state.items[i].count,0)
   const incentive=discount?B('coupon',icon('paper',17)+'<span>平台满 300 减 30</span><strong>'+(saved?'已使用　✓':'使用')+'</strong>','voucher','aria-pressed="'+state.use+'"'):''
   const amount=k===3?'实付':'应付'
   const go=k===3?A('orders','查看订单 '+icon('right'),'cta'):B('next '+k,pathName[k+1]==='收银台'?'提交订单 '+icon('right'):k===2?'确认支付 '+icon('right'):'去结算 '+icon('right'),'cta',count?'':'disabled')
   return D('receipt',stamp+'<small>MY MARKET　 /　 '+(k===3?'RECEIPT':'SUMMARY')+'</small><h2>'+(k===3?'付款凭证':'费用明细')+'</h2>'+
    label('商品金额 · '+count+' 件',money(total))+label('运费','免运费')+(flash?label('秒杀优惠','− ¥ 100.00'):label('优惠抵扣',saved?'− '+money(saved):'¥ 0.00'))+(k<2?incentive:'')+
    D('due','<span>'+amount+'金额</span><b>'+money(total-saved-(flash?100:0))+'</b>')+go+
    (k===3?'':'<small class="tr-assurance">'+icon('shield',15)+(k===2?'付款后可在订单中查看结果':'提交前将再次核对价格与库存')+'</small>'))
 }
 function commerce(k,state,flash=false) {
   const allIDs=Object.keys(state.items).map(Number),ids=allIDs.filter(i=>state.items[i].checked)
   const total=ids.reduce((n,i)=>n+prices[i]*state.items[i].count,0)
   const discount=!flash&&ids.some(i=>i<9)&&total>=300?30:0
   const deliveryNeeded=ids.some(i=>i<9),workspaceNeeded=ids.some(i=>i>=9)
   const subject=flash?'S-1062':'C-1028'
   const top=head(pathName[k],titles[k],progress(k,['选购','确认','支付','完成']))
   let main=''
   if(k===0)main=D('subline',actions(B('all',icon('check',13),'tick','aria-label="全选" aria-pressed="'+(allIDs.length===ids.length)+'"'),'全选　<small>'+ids.length+' / '+allIDs.length+'</small>')+moreLink('catalog','继续选购'))+(allIDs.length?allIDs.map(i=>rowItem(state,i,true)).join(''):notice('购物车里还没有商品','去本周精选看看。','bag'))
   if(k===1)main=(deliveryNeeded?box('收货信息',D('address',mark('user')+info('林一　138 **** 6231',delivery[state.addr])+B('addr '+(1-state.addr),'更换','plain')),moreLink('addresses','地址簿')):'')+
    fileHead('核对商品','<small>共 '+ids.length+' 家店铺　·　分别履约</small>')+ids.map(i=>rowItem(state,i,false)).join('')+
    (deliveryNeeded?'<input aria-label="买家留言" placeholder="给商家留言（选填）" maxlength="120">':'')
   if(k===2)main=box('支付方式',options('pay',state.pay,[info('微信支付','通过微信完成本次支付'),info('支付宝','通过支付宝完成本次支付'),info('储蓄卡','尾号 6231')]),'<small>'+icon('clock',15)+'　剩余 14 : 36</small>')+
     box('订单信息',ids.map(i=>lineItem(i,state.items[i].count,state.items[i].color,state.place)).join(''),'<small>'+subject+'</small>')
   if(k===3)main=box('已收到付款',notice(subject+'　·　12 月 15 日 18:36',ids.length===2?'两家店铺已分别收到订单。':'订单详情可在个人中心查看。','check')+
    ids.map(i=>lineItem(i,state.items[i].count,state.items[i].color,state.place)).join('')+
    (deliveryNeeded?D('ship',mark('box')+info('商家备货中',delivery[state.addr])+moreLink('orders','查看订单')):'')+
    (workspaceNeeded?D('ship',mark('layers')+info('权益已发放',places[state.place])+moreLink('ai','去工作台')):''))
   return D('purchase',top+spread(main,summary(state,k,ids,total,discount,flash)+
     D('help',(k<2&&workspaceNeeded?notice('权益归属','数字商品将发到所选工作空间，请先核对接收方。','layers'):'')+moreLink('assistant','需要帮助？联系商城助手'))))
 }
 pathKey.forEach((id,k)=>page(id,commerce(k,current)))
 page('flashPay',commerce(2,basketState(0),true))
 page('flashDone',commerce(3,basketState(0),true))
 window.tradeVariant=(id,i,body,n,c)=>{
   if(!pathKey.includes(id))return body
   if(!continuation||continuation!==location.hash)current=basketState(goods[i]?i:undefined,n,c)
   continuation=null
   return D('page',commerce(pathKey.indexOf(id),current))
 }
 function purchaseStep(action,a,b) {
   const route=location.hash.slice(1).split('/'),k=pathKey.indexOf(route[0])
   const state=current, item=state.items[a]
   if(action==='toggle')item.checked=!item.checked
   if(action==='all'){
     const checked=!Object.values(state.items).every(x=>x.checked)
     Object.values(state.items).forEach(x=>x.checked=checked)
   }
   if(action==='save')item.saved=!item.saved
   if(action==='remove')delete state.items[a]
   if(action==='qty')item.count=Math.min(36,Math.max(1,item.count+Number(b)))
   if(action==='coupon')state.use=!state.use
   if(action==='color')state.items[0].color=+a
   if(['addr','place','pay'].includes(action))state[action]=+a
   if(action==='next'){
     if(route[0]==='flashPay'){location.hash='flashDone';return}
     const selected=Object.keys(state.items).filter(id=>state.items[id].checked)
     if(!selected.length)return
     const id=selected[0],it=state.items[id]
     const suffix=selected.length===1?'/'+id+'/'+it.count+'/'+it.color:'/mix'
     continuation='#'+pathKey[k+1]+suffix
     location.hash=continuation
     return
   }
   const body=document.querySelector('.tr-purchase')
   const note=body.querySelector('input')?.value
   body.outerHTML=commerce(k<0?2:k,state,route[0]==='flashPay')
   if(note)document.querySelector('.tr-purchase input').value=note
 }


 const records=[
   [0,'M-1028','待收货','order','查看物流','track','12.15','快件已到达杭州转运中心',369],
   [9,'M-1029','已发放','digitalOrder','查看余额','wallet','12.15','已发至青屿工作室',100],
   [2,'M-1006','已完成','delivered','写评价','write','12.10','本人签收 · 待评价',129],
   [4,'M-0962','待付款','pending','去支付','singlePay','12.09','请在 12 分钟内付款',559]
 ]
 const orderCard=([i,code,status,url,action,cta,date,hint,amount])=>'<section class="tr-record" data-status="'+status+'">'+
   D('shop',A(i>8?'digital':'shop',name(i)+'　›')+'<small>'+code+'　 /　 2026.'+date+'</small><b>'+status+'</b>')+
   lineItem(i)+D('status',actions(icon(i===9?'layers':'clock'),'<small>'+hint+'</small>')+actions('<span>'+(status==='待付款'?'应付':'实付')+'　'+money(amount)+'</span>',A(url,'订单详情','plain'),A(cta,action,'outline')))+'</section>'
 const orderTabs=['全部','待付款','待收货','已发放','已完成']
 const tabBar=(xs,key,selected=0)=>D('tabs',xs.map((x,j)=>B(key+' '+j,x,'tab','aria-pressed="'+(selected===j)+'"')).join(''))
 page('orders',head('我的订单','Orders',moreLink('returns','售后记录'))+D('orderbar',tabBar(orderTabs,'filter')+'<label>'+icon('search',16)+'<input type="search" aria-label="搜索订单" placeholder="订单号、店铺或商品名称"></label>')+D('orders',records.map(orderCard).join('')+'<p class="tr-no" hidden>没有找到匹配的订单，请更换关键词或筛选条件。</p>'))
 page('receive',head('确认收货','Delivery',moreLink('order','返回订单'))+spread(
    box('已收到这件商品？',lineItem(0)+notice('请先检查商品','确认包装、数量和外观完好后再确认收货。','box')+actions(A('track','还没收到','plain'),A('orders','确认收货','cta')),'<small>M-1028</small>'),
    box('配送信息',notice('顺丰速运 · SF 9120 3028',delivery[0],'user')+moreLink('messages','联系店铺'))))
 const routeSteps=[['杭州转运中心　·　运输中','12.15　17:36','快件已到达杭州转运中心，下一站为西湖区派送网点。'],['上海集散点','12.15　13:04','快件已从上海集散点发往杭州。'],['顺丰速运已揽件','12.15　10:22','寄件人已将包裹交给快递员。'],['商家已创建运单','12.15　09:20','运单号 SF 9120 3028。']]
 const log=xs=>D('log',xs.map(([t,date,d])=>D('event',info(t,d)+'<small>'+date+'</small>')).join(''))
 const to=box('收货人',notice('林一　138 **** 6231',delivery[0],'user'))
 const orderAmount=box('支付信息',label('商品金额',money(399))+label('运费','免运费')+label('优惠券','− ¥ 30.00')+label('实付金额','<strong>¥ 369.00</strong>')+label('支付方式','微信支付'))
 const service=actions(A('messages','联系店铺','plain'),A('refund','申请售后','outline'),A('receive','确认收货','cta'))
 const trackTop=D('transit',stamp+'<small>SF EXPRESS　 /　 9120 3028</small><h2>预计 12 月 17 日送达</h2>'+progress(2,['已付款','已揽收','运输中','签收']))
 page('order',head('订单详情','Order Nº 1028',moreLink('orders','全部订单'))+spread(trackTop+box('物流动态',log(routeSteps.slice(0,2)),moreLink('track','查看全部'))+box('山序器物',lineItem(0)+service,'<small>订单号　M-1028</small>'),to+orderAmount+moreLink('assistant','咨询订单进度')))
 page('track',head('物流追踪','Shipment',moreLink('order','返回订单'))+spread(trackTop+box('顺丰速运',log(routeSteps),'<small>1 个包裹</small>'),to+box('包裹内容',lineItem(0)+service)))
 const simpleOrder=(k,pay,infoHTML)=>{const [i,id,status,url,action,cta,date]=records[k]
   page(url,head('订单详情','Order Nº '+id.slice(2),moreLink('orders','全部订单'))+spread(box(status,lineItem(i)+infoHTML+actions(A('messages','联系店铺','plain'),A(cta,action,'cta')),'<small>2026.'+date+'</small>'),box('订单信息',label('订单号',id)+label('店铺',name(i))+label(pay,money(prices[i])))))}
 simpleOrder(1,'实付金额',notice('青屿工作室　·　WS-024','发放编号 F-20261215　·　12 月 15 日 18:36 到账','layers')+actions(A('ledger','查看流水','plain'),A('walletRefund','申请退款','plain')))
 simpleOrder(2,'实付金额',notice('已签收','12 月 10 日 11:58　·　本人签收','box'))
 simpleOrder(3,'应付金额',notice('剩余 12 分 06 秒','超时将自动关闭订单。','clock')+A('cancel','取消订单','plain'))
 const refunds=[['R-632',0,'待商家处理','配送异常','refundProgress',369],['R-571',3,'退款成功','不再需要','refunded',238]]
 const refundCard=([code,i,status,reason,url,amount])=>D('record',D('shop',name(i)+'<small>'+code+'</small><b>'+status+'</b>')+lineItem(i)+D('status',info('仅退款　·　'+reason,'申请金额 '+money(amount))+moreLink(url,'查看详情')))
 page('returns',head('我的售后','Aftercare',moreLink('orders','查看订单'))+spread(refunds.map(refundCard).join(''),box('申请售后',notice('选择需要处理的商品','进入订单详情，按商品分别提交申请。可退金额根据订单实付和已申请的金额计算。','paper')+moreLink('messages','联系店铺'))))
 const refundAmount=box('退款明细',label('商品金额',money(399))+label('分摊优惠','− ¥ 30.00')+label('退款处理中',money(0))+label('可退金额','<b>¥ 369.00</b>')+notice('原路退回','商家同意后退回至微信支付。','wallet'))
 const input=(name,field)=>'<label class="tr-field"><span>'+name+'</span>'+field+'</label>'
 page('refund',head('申请售后','Request a refund',moreLink('order','返回订单'))+spread(
    box('售后商品',lineItem(0),'<small>M-1028</small>')+
    box('退款申请','<form data-target="refundProgress">'+input('服务类型','<select><option>仅退款</option><option>退货退款</option></select>')+input('申请原因','<select><option>配送异常</option><option>商品破损</option><option>未按时发货</option></select>')+
    input('退款金额（元）','<input type="number" required min="0.01" step="0.01" max="369" value="369.00">')+
    input('补充说明','<textarea rows="3" maxlength="300">订单配送超时，申请退款。</textarea>')+
    input('上传凭证','<input type="file" accept="image/*" multiple>')+actions(A('order','暂不申请','plain'),'<button type="submit" class="tr-cta">提交申请 '+icon('right')+'</button>')+'</form>'),refundAmount+moreLink('messages','联系店铺')))
 page('refundProgress',head('售后进度','Claim Nº 632',moreLink('returns','我的售后'))+spread(
    box('等待商家处理',progress(0,['已提交','商家审核','退款到账'])+log([['退款申请已提交','12.15　19:30','山序器物已收到申请，审核结果将在此更新。']])+moreLink('messages','联系店铺'))+
    box('申请内容',lineItem(0)+label('服务类型','仅退款　·　配送异常')+label('申请金额','<b>¥ 369.00</b>'),'<small>R-632</small>'),box('退款去向',notice('微信支付','申请通过后将退回至原支付账户。','wallet')+moreLink('order','查看原订单'))))
 page('refunded',head('退款完成','Claim Nº 571',moreLink('returns','我的售后'))+spread(
   box('¥ 238.00 已原路退回',log([['退款成功','12.12　15:16','已退回至支付宝，请留意账单。'],['商家同意退款','12.12　14:30','已向支付渠道提交退款请求。'],['已提交申请','12.11　19:08','不再需要此商品。']])),box('退款商品',lineItem(3),'<small>R-571</small>')))
 const shortcuts=['我的订单:orders:paper','售后记录:returns:box','收货地址:addresses:shop','我的评价:reviews:chat','优惠券:coupons:wallet','我的收藏:saved:heart','店铺消息:messages:chat','我的举报:reports:shield','商家入驻:join:shop']
 const shortcutsList=D('shortcuts',shortcuts.map(v=>{const [title,id,key]=v.split(':');return A(id,icon(key,18)+'<span>'+title+'</span>'+icon('right',15),'go')}).join(''))
 page('me',head('个人中心','My account',moreLink('signin','退出登录'))+D('account',D('identity',stamp+'<small>MY MARKET　 /　 MEMBER Nº 0024</small><h2>林一</h2>'+moreLink('workspace','青屿工作室'))+
  D('perks',[['orders','1','待付款'],['track','1','待收货'],['write','1','待评价'],['claimed','3','优惠券']].map(([id,value,label])=>A(id,'<em>'+value+'</em><small>'+label+'</small>','countlink')).join('')))+spread(fileHead('最近订单',moreLink('orders','全部记录'))+records.slice(0,2).map(orderCard).join(''),shortcutsList))
 page('addresses',head('收货地址','Address book',A('addressEdit','＋ 新增地址','cta'))+D('addressbook',delivery.map((a,i)=>box(['杭州 · 家','上海 · 公司'][i],notice('林一　138 **** 6231',a,'user')+actions(A('addressEdit','编辑地址','plain'),B('setdefault '+i,i?'设为默认':'默认地址','outline','aria-pressed="'+!i+'"')))).join('')))
 page('addressEdit',head('编辑收货地址','Address',moreLink('addresses','地址簿'))+spread(box('收货信息','<form data-target="addresses">'+[['收件人','林一'],['手机号','138 **** 6231'],['省市区','浙江 杭州 西湖区'],['详细地址','云栖路 16 号 2 幢 601']].map(([x,v])=>input(x,'<input value="'+v+'" required>')).join('')+actions(A('addresses','取消','plain'),'<button class="tr-cta">保存地址</button>')+'</form>'),box('配送说明',notice('实体商品使用收货地址','数字商品将发至授权工作空间，不需要邮寄。','box'))))
 const couponData=[['平台通用券','全场实体商品可用','checkout'],['山序器物店铺券','仅限本店实体商品','shop'],['AI 余额充值券','仅限 AI 充值商品','credit']]
 const couponHTML=(mode)=>D('tickets',couponData.map(([title,scope,url],i)=>D('ticket t'+i,stamp+'<small>MY MARKET　 /　 Nº 00'+(7+i)+'</small><div><em>¥</em>'+(30-i*10)+'<span>满 '+(300-i*100)+' 元可用</span></div><h2>'+title+'</h2><span>'+scope+'</span>'+D('status','<small>有效期至 2026.'+(mode===2?'11.30':'12.31')+'</small>'+(mode===2?'已过期':mode===1?A(url,'去使用','outline'):B('claim','领取','outline'))))).join(''))
 const couponView=i=>head('优惠券','Vouchers',moreLink('catalog','去商城'))+tabBar(['领券中心','我的券','已过期'],'coupons',i)+couponHTML(i)+D('help',notice('使用说明','每张券限领一次。达到使用门槛后可在确认订单时选择，过期后自动失效。','paper'))
 page('coupons',couponView(0));page('claimed',couponView(1))


 const conversations=[
   ['山序器物',0,'这盏灯放在床头看书合适吗？','灯罩能把光线集中在下方，适合床头阅读。建议放在床头柜靠外的一侧，避免直视光源。'],
   ['构造实验室',4,'这款键盘能同时连接两台设备吗？','支持多设备切换，连接后可以用快捷键切换。'],
   ['My Market AI',9,'我买的额度在哪里查看？','请进入工作台，选择青屿工作室，在订单与流水中查看到账记录。']
 ]
 const dialogue=i=>{const [shop,index,a,b]=conversations[i]
   return D('conversation',D('threads',conversations.map(([s,j],k)=>B('thread '+k,pic(j)+s,'thread','aria-pressed="'+(i===k)+'"')).join(''))+
    D('chat',fileHead(shop,moreLink('block','设置'))+'<small>今天　15:42</small>'+D('sent',a)+D('answer',b)+D('msgitem',lineItem(index)+moreLink(index===9?'credit':'product/'+index,'查看商品'))+
    '<form class="tr-compose"><input placeholder="输入消息…" aria-label="输入消息" maxlength="220" required><button class="tr-cta">发送</button></form>'+moreLink('report','举报消息')))
 }
 page('messages',head('店铺消息','Messages',A('newChat','＋ 发起会话','outline'))+dialogue(0))
 function filterOrders(){
  const q=document.querySelector('.tr-orderbar input').value.trim().toLowerCase()
  const index=+document.querySelector('.tr-orderbar [aria-pressed="true"]').dataset.tr.split(' ')[1]
  document.querySelectorAll('.tr-record').forEach(el=>{el.hidden=!!((index&&el.dataset.status!==orderTabs[index])||!el.textContent.toLowerCase().includes(q))})
  document.querySelector('.tr-no').hidden=!!document.querySelector('.tr-record:not([hidden])')
 }
 document.addEventListener('input',e=>{if(e.target.matches('.tr-orderbar input'))filterOrders()})
 document.addEventListener('submit',e=>{
   if(!e.target.closest('.tr-page'))return
   e.preventDefault()
   if(e.target.matches('.tr-compose')){
     const message=document.createElement('div')
     message.className='tr-sent'
     message.textContent=e.target.querySelector('input').value
     e.target.before(message);e.target.reset()
   }else if(e.target.dataset.target)location.hash=e.target.dataset.target
 })
 document.addEventListener('click',e=>{
   const t=e.target.closest('[data-tr]')
   if(!t)return
   const [act,a,b]=t.dataset.tr.split(' ')
   if(act==='filter'){
    t.parentNode.querySelectorAll('button').forEach(btn=>btn.setAttribute('aria-pressed',t===btn));filterOrders()
   }else if(act==='coupons')document.querySelector('.tr-page').innerHTML=couponView(+a)
   else if(act==='claim'){t.textContent='已领取';t.disabled=true}
   else if(act==='thread')document.querySelector('.tr-conversation').outerHTML=dialogue(+a)
   else if(act==='setdefault')document.querySelectorAll('.tr-addressbook button').forEach(el=>{el.setAttribute('aria-pressed',el===t);el.textContent=el===t?'默认地址':'设为默认'})
   else purchaseStep(act,a,b)
 })
 window.addEventListener('hashchange',()=>{
   if(location.hash==='#flashPay')current=basketState(0)
   if(!location.hash.includes('/')&&pathKey.includes(location.hash.slice(1)))current=basketState()
 })
})()
