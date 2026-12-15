// Four different reading modes: shop report, cohort study, studio and gateway.
;(() => {
  const d = (name, content) => div('wk-'+name, content)
  const arr = (count, fn) => Array.from({length:count}, (_,i) => fn(i)).join('')
  const tag = (x) => '<span class="wk-tag">'+x+'</span>'
  const splitView = (left,right,style='') => d('split '+style,d('column',left)+d('column',right))
  const head = (name, action='') => d('head','<h2>'+name+'</h2>'+action)
  const box = (body,style='') => d('box '+style,body)
  const stat = (label,amount,extra='') => d('stat',small(label)+'<strong>'+amount+'</strong>'+small(extra))
  const rel = (id,txt) => link(txt+' '+icon('right',15),id,'wk-more')
  const date = tag('09 — 15 DEC　 /　 2026')
  const top = (section,title,action) => d('head wk-top',d('tit',tag(section)+'<h1>'+title+'</h1>')+row(action))
  const wrap = (id,body) => {
    pages[id].mode = 'wide'
    pages[id].body = d('page wk-'+id,body)
  }
  const choice = (key,names) => d('choice',names.map((name,i) =>
    '<button type="button" data-wk-action="'+key+'" data-value="'+i+'" aria-pressed="'+(i===0)+'">'+name+'</button>').join(''))
  const lineAxis = values => d('axis',values.map(v => '<span>'+v+'</span>').join(''))
  const controls = {}

  // Storefront performance. Daily values feed the totals and all chart labels.
  const series = [
    [4160,4890,3820,6050,5270,7930,6530],
    [23,20,22,25,28,36,32]
  ]
  function revenue(i=0){
    const data = series[i]
    const total = data.reduce((a,b)=>a+b)
    const amount = v => (i?'':'¥ ')+v.toLocaleString('en-US')
    const scale = i?40:9000
    const xy = data.map((v,n)=>[n*100,180-v*180/scale])
    const path = xy.reduce((p,[x,y],k) => !k?'M0 '+y:p+'C'+(x-58)+' '+xy[k-1][1]+' '+(x-42)+' '+y+' '+x+' '+y,'')
    const figure = '<svg viewBox="0 0 600 180" preserveAspectRatio="none" height="175" width="100%" aria-hidden="true">'+
      '<defs><linearGradient id="wk-rose" x2="0" y2="1"><stop stop-color="#ad6950" stop-opacity=".34"/><stop offset="1" stop-color="#ad6950" stop-opacity=".015"/></linearGradient></defs>'+
      arr(4,n=>'<path d="M0 '+(n*60)+'H600" stroke="#2f19151e" stroke-dasharray="3 4"/>')+
      '<path d="'+path+'V180H0Z" fill="url(#wk-rose)"/><path d="'+path+'" fill="none" stroke="#812e25" stroke-width="2.25" vector-effect="non-scaling-stroke"/></svg>'
    const dots = xy.map(([x,y],k)=>{
      const at='style="left:calc('+x/6+'% + '+(6-x/50)+'px);top:'+y/1.8+'%"'
      return '<button type="button" aria-label="12 月 '+(k+9)+' 日 '+amount(data[k])+'" class="wk-point '+(k===5?'wk-peak':'')+'" '+at+'></button><span class="wk-tip" '+at+'>'+amount(data[k])+'</span>'
    }).join('')
    return d('figure',amount(total)+'<em>↑ '+(i?'8.1':'12.4')+'%　较上周</em>')+
      d('graph',d('units',(i?['40','20','0']:['9k','4.5k','0']).map(small).join(''))+figure+dots)+
      lineAxis(['12.09','10','11','12','13','14','15'])
  }
  controls.revenue = (el,i) => {el.querySelector('.wk-chart').innerHTML=revenue(i)}
  const cash = box(head('近七日经营',choice('revenue',['支付金额','订单量']))+d('chart',revenue())+
    d('totals',stat('支付订单','186 笔','')+stat('客单价','¥ 207.80','')+stat('退款率','1.6%','')))
  const jobs = [
    ['box','待发货','最早订单已等待 3 小时',12,'shopOrders'],
    ['wallet','售后申请','1 笔配送异常',3,'service'],
    ['chat','评价待回复','最近一条来自张可',6,'feedback'],
    ['layers','低库存提醒','胡桃木矮凳仅剩 2 件',2,'stock']
  ]
  const desk = box(head('今日待办',tag('15 DEC'))+jobs.map(([ic,label,text,count,id]) =>
    link(icon(ic,20)+d('jobtext',strong(label)+small(text))+'<em>'+String(count).padStart(2,'0')+'</em>'+icon('right',16),id,'wk-job')).join('')+
    link('查看店铺前台 '+icon('right',16),'shop','wk-view'))
  const topItems = [[0,28,10332],[2,48,6192],[6,8,5440]].map(([i,n,v],k)=>
    link('<em>0'+(k+1)+'</em>'+pic(i,'thumb')+d('item',strong(goods[i])+small('售出 '+n+' 件'))+strong('¥ '+v.toLocaleString('en-US')),'product/'+i,'wk-itemrow')).join('')
  const collection = box(head('单品成交排行',rel('products','商品管理'))+topItems)
  const cover = link(tag('山序器物　 /　 12 月选物')+'<h2>冬日书房</h2>'+small('首页栏目　·　4 件商品')+d('go','查看陈列　'+icon('right',16)),'category','wk-cover')
  wrap('merchant',top('SHAN XU　/　STORE REPORT','经营概览',date+btn('＋ 发布商品','edit'))+
    splitView(cash,desk)+splitView(collection,cover,'wk-second')+head('最近订单',rel('shopOrders','所有订单'))+mOrders)

  // Conversion explorer. Each rate has its own denominator; no additive funnel.
  const cohorts = [
    ['支付转化率','68.4%', '12,860','结算单', [65.2,67.1,67.9,68.7,72.4,67.8,69.1], [67,84,71], '完成支付的结算单占全部结算单的比例。跨商品类型的结算单按各自范围去重。'],
    ['加购率','16.8%', '67,410','商品详情访问', [13.2,13.8,15.1,17.2,20.4,19.8,17.1], [18,13,12], '查看商品详情后加入购物车的访问占比。'],
    ['退款件数占比','1.2%', '9,633','已付商品件数', [1.8,1.5,1.1,1.3,1.4,0.6,0.7],[1.4,0.3,0.9],'已退款商品件数占已付款商品件数的比例。'],
    ['咨询后购买率','28.6%', '1,283','咨询会话', [21.4,26.3,29.6,34.4,32.4,29.5,27.1],[26,33,31],'发起咨询后，归因窗口内产生购买的会话占比。']
  ]
  function compare(i=0){
    const [label,num,n,unit,rates,ratios,text]=cohorts[i]
    const cap=[80,25,2,40][i]
    return head(label+'趋势',small('按日　·　UTC'))+
      d('bars',rates.map((v,k)=>'<div style="--level:'+v*100/cap+'%"><b>'+v.toFixed(1)+'</b><i></i>'+small('12.'+String(k+9).padStart(2,'0'))+'</div>').join(''))+
      d('rule',tag('样本　'+n+'　/　'+unit)+p(text))+
      d('ratio',head('按商品类型',small(label))+['实体商品','AI 余额','订阅月卡'].map((n,j)=>d('barrow','<span>'+n+'</span>'+progress(ratios[j])+strong(ratios[j]+'%'))).join(''))
  }
  controls.cohorts=(el,i)=>{el.querySelector('.wk-compare').innerHTML=compare(i)}
  const selection = choice('cohorts',cohorts.map(([name,value,n])=>small(name)+'<em>'+value+'</em>'+small('样本 '+n)))
  const queueList = (items)=>items.map(([count,label,remark,id])=>link('<em>'+count+'</em>'+d('queueLabel',strong(label)+small(remark))+icon('right',16),id,'wk-queue')).join('')
  const operations = box(head('运营队列',tag('15 DEC'))+queueList([
    ['02','商品待审核','山序器物、My Market AI','moderateProducts'],
    ['01','入驻申请','山序器物 · 10:24','applications'],
    ['02','举报与申诉','1 项待认领，1 项申诉中','govern'],
    ['01','退款待执行','R-632 · ¥ 369.00','disputes'],
    ['03','可重试任务','含 AI 余额发放','fulfill']
  ])+hr+head('数据质量')+p('12 月 14 日至 15 日的部分数据仍在归因窗口内，结果可能调整。')+rel('metrics','查看全部 14 个指标'))
  wrap('analytics',top('OPERATIONS　/　WEEKLY','经营分析',date+btn('指标查询','metrics'))+selection+
     splitView(box(d('compare',compare())),operations)+head('平台每日明细')+
     data('搜索日期或维度','日期（UTC）|维度|样本量|支付转化率|数据质量','12.15|全平台|1,965|69.1%|!暂定;12.14|全平台|1,871|67.8%|!暂定;12.09|全平台|1,742|65.2%|+已稳定'))

  // Delicate engraved line studies differentiate the model families.
  function engraving(k){
    const strokes=arr(27,i=>{
      const angle=(i-13)*[5,4,3,2,4,3][k]
      const shape=[
        '<ellipse rx="32" ry="15" cx="0" cy="1"/>',
        '<rect x="-23" y="-23" width="46" height="46" rx="10"/>',
        '<path d="M-32 15L0 -34L32 15Z"/>',
        '<circle r="19" cx="14" cy="1"/>',
        '<path d="M-20 0Q0 -60 20 0Q0 60 -20 0Z"/>',
        '<rect x="-28" y="-15" width="56" height="30" rx="1"/>'
      ][k]
      return '<g transform="rotate('+angle+') scale('+(1-i*.018)+')">'+shape+'</g>'
    })
    return '<svg viewBox="-38 -38 76 76" width="70" height="70" stroke="currentColor" stroke-width=".75" fill="none" aria-hidden="true">'+strokes+'</svg>'
  }
  const stamp=arr(58,i=>{
    const t=i/57
    const a=(110-t*190).toFixed(1)
    const b=(130+t*116).toFixed(1)
    const c=(300-t*410).toFixed(1)
    return '<path d="M-10 '+a+' C115 '+(40+t*280)+' 110 '+b+' 260 '+(105+t*100)+' S445 '+c+' 572 '+(175-t*55)+'"/>'
  })
  const wave = '<svg width="540" height="280" viewBox="0 0 540 280" preserveAspectRatio="none" fill="none" stroke="currentColor" stroke-width=".7" aria-hidden="true">'+stamp+'</svg>'
  const atelier = d('studio',wave+d('studiotext',tag('青屿工作室　 /　 WS-024')+'<h1>下午好，林一</h1>'+p('最近使用 Atlas Pro，月卡剩余额度 ¥162.00。')+
      row(btn('开始新对话　＋','newSession')+ghost('接入 API','access'))))
  const meters=d('meters',stat('已结算请求','12,846','较上周 +8.4%')+
    stat('输入 Tokens','8.62 M','本周累计')+stat('输出 Tokens','2.14 M','本周累计')+stat('消费金额','¥ 36.91','日均 ¥5.27'))
  const activity = box(head('调用分布',rel('usage','用量分析'))+
    d('activity',arr(7,r=>'<div>'+small('12.'+String(9+r).padStart(2,'0'))+arr(24,h=>{
      const interval=(h<7?.11:h<9?.34:h<13?.64:h<15?.48:h<19?.9:.48)
      const level=Math.min(1,interval*(.4+Math.abs(Math.sin((h+r*24)*12))))
      return '<span title="12 月 '+(r+9)+' 日 '+h+' 时" style="--opacity:'+(h>18&&r===6?0:level)+'"></span>'
    })+'</div>'))+lineAxis(['00:00','06:00','12:00','18:00','24:00'])+hr+between(small('小时请求量　·　本地时间')+d('key','低'+arr(5,k=>'<i style="opacity:'+(k+1)/5+'"></i>')+'高')))
  const sessionList=box(head('最近对话',rel('console','前往工作台'))+
    ['桌灯文案','商品图拍摄建议','店铺简介'].map((label,i)=>link(icon('chat',17)+strong(label)+small(modelNames[i])+small(['16:24','昨天','12.10'][i]),'console','wk-history')).join(''))
  const balance=box(tag('按量账户余额')+d('figure','¥ 286.40')+between(rel('ledger','订单与流水')+btn('充值','credit')),'wk-balance')
  wrap('ai',atelier+head('近七日用量',date)+meters+splitView(activity+sessionList,planBars+balance))

  // Compact gateway telemetry and a service status history.
  function pulse(k=0){
    const labels=['请求量 / 分钟','P99 延迟 / 毫秒']
    const v=Array.from({length:60},(_,n)=>Math.floor((k?350:95)+Math.sin(n/6)*(k?50:35)+Math.abs(Math.sin(n*9.23))*(k?110:36)+(n===44?(k?370:54):0)))
    if(!k)v[59]=137
    const top=Math.max(...v)
    return between(small(labels[k])+small('峰值　'+top))+
      d('pulse',v.map((h,n)=>'<i title="'+(n===59?'现在':59-n+' 分钟前')+'　'+h+'" style="height:'+h/top*100+'%"></i>').join(''))+
      lineAxis(['17:30','17:45','18:00','18:15','18:30'])
  }
  controls.pulse=(el,i)=>{el.querySelector('.wk-telemetry').innerHTML=pulse(i)}
  const traffic=box(head('最近一小时',choice('pulse',['请求量','P99 延迟']))+d('telemetry',pulse())+
    d('gatewaymarks',stat('当前吞吐','137 RPM')+stat('活跃连接','197')+stat('连续超时','3 次')),'wk-dark')
  const states=box(head('服务健康',rel('providers','熔断观测'))+
    ['Gateway','Router','Billing'].map((name,k)=>d('health',between(strong(name)+small(['99.98%','99.96%','100%'][k]))+d('marks',arr(42,n=>'<i class="'+(n===34-k*2&&k<2?'wk-lag':'')+'"></i>')))).join('')+
    between(small('过去 24 小时')+small('当前'))+hr+rel('channels','华南备线　·　冷却中'))
  const modelsRank = box(head('销售构成',rel('sales','销售统计'))+d('ringarea',d('ring',d('ringlabel',tag('结算金额')+'<b>¥ 68,429</b>'))+d('ringlist',
    ['Atlas Pro','Cedar Code','Lumen Fast','其他'].map((v,i)=>between('<i></i>'+v+strong([52,27,15,6][i]+'%'))).join(''))))
  wrap('overview',top('AI GATEWAY　/　MONITOR','网关总览',flag('服务运行中')+date)+
    d('meters',stat('调用请求','1,284,906','近七日 +12.6%')+stat('请求成功率','99.92%','较上期 +0.08 个百分点')+stat('活跃租户','2,481','较上期 +6.2%')+stat('已结算金额','¥ 68,429','较上期 +8.1%'))+
    splitView(traffic,states)+splitView(modelsRank,detail('资金池','当前余额~¥ 286,520|在途预扣~¥ 391|账目差异~1 个租户',rel('reconcile','对账检查')))+head('最近账单',rel('bills','查看明细'))+billTable)


  // Model comparison and conversation.
  const notes = [
    '长文归纳、文案草拟与多轮对话。',
    '快速响应，适合实时分类和批量摘要。',
    '理解代码结构，辅助重构与编写测试。',
    '轻量文本处理，适合高频短对话。',
    '将图片中的信息整理成结构化文字。',
    '复杂条件推理与多步骤任务规划。'
  ]
  const types = ['通用','低延迟','编程','轻量','多模态','推理']
  function models(i=0){
    return modelNames.map((x,j)=>i && i!==j+1?'':link(
      d('icon wk-i'+j,engraving(j)+tag(types[j]))+'<h2>'+x+'</h2>'+p(notes[j])+small([128,64,128,32,64,128][j]+'K 上下文　 /　 流式输出')+hr+
      between('输入 ¥'+modelPrices[j][0]+'　输出 ¥'+modelPrices[j][1]+icon('right',18)),
      j?'model/'+j:'model','wk-model')).join('')
  }
  controls.model=(el,i)=>{el.querySelector('.wk-modelsgrid').innerHTML=models(i)}
  wrap('models',top('MODEL LIBRARY　/　06','模型目录',rel('access','接入 API'))+choice('model',['全部',...types])+
    p('输入与输出分别计费，单价为每百万 Tokens 的人民币价格。')+d('modelsgrid',models()))

  const userTurn = d('ask',pic(0,'thumb')+d('request',small('LT-028　 /　 樱桃红')+strong('给这盏红色桌灯写三句不同风格的介绍。')))
  const assistantTurn = d('answer',engraving(0)+d('message',tag('ATLAS PRO　 /　 16:24')+
    '<h2>三种写法，三处落点。</h2>'+
    [['首页主图','一盏樱桃红，把傍晚的光留在书桌上。'],['产品手册','圆润的金属灯罩向下收拢光线，在桌面铺开一圈暖光。'],['社交分享','天黑得早了。开灯，翻到昨晚折角的那一页。']].map(([k,v],i)=>d('sentence',small('0'+(i+1)+'　/　'+k)+v)).join('')+
    small('输入 24　 ·　 输出 96 Tokens　 ·　 1.2 秒')+hr+
    '<button class="wk-copy" type="button">复制回复</button>'))
  wrap('console',top('STUDIO　 /　 对话工作台','桌灯文案',ghost('对话设置','settings')+btn('＋ 新对话','newSession'))+
    d('studiochat',d('threadlist',tag('RECENT')+['桌灯文案','商品图拍摄建议','店铺简介'].map((x,i)=>link(x+small(['今天　16:24','昨天　14:15','12 月 10 日'][i]),'console','wk-thread')).join('')+rel('history','客服执行记录'))+
    d('transcript',between(rel('models','Atlas Pro')+flag('流式输出已开启'))+userTurn+assistantTurn+
    d('composer','<textarea placeholder="继续聊聊这盏灯…" aria-label="输入对话草稿"></textarea>'+between(small('128K 上下文　 /　 Studio 月卡')+rel('newSession','另起对话'))))))

  // Transition summaries allow triage directly from each list.
  const counters = {
    products:['在售商品~2~占 40%','等待审核~1~手缝皮革手帐','低库存~2~可售少于 10 件','待提交~1~胡桃木矮凳'],
    members:['店主~01~林一','店铺员工~02~商品维护 · 订单处理','最近加入~12.10~李明'],
    shopOrders:['待发货~01~M-1028','配送中~01~M-1026','已完成~01~M-1005','售后中~01~M-0961'],
    applications:['待审核~01~最早 12.15 10:24','已开店~01~青屿设计室','已退回~01~纸上集'],
    moderateProducts:['待审核~02~实体 1 · 订阅 1','已发布~01~构造实验室','最早申请~10:24~山序器物'],
    service:['待审核~01~配送异常','待处理金额~¥ 369~1 件商品','已完成退款~¥ 238~原支付渠道'],
    marketing:['累计领取~3,210~2 个发放中模板','累计核销~1,544~核销率 48.1%','可用券~1,666~有效期内'],
    govern:['待认领~01~消息举报','待复核~01~评价申诉','最早提交~12.12~G-061'],
    disputes:['待商家处理~01~构造实验室','可执行退款~01~山序器物','待退款金额~¥ 369~原支付渠道'],
    keys:['可用密钥~02~设计环境 · 商品服务','已撤销~01~临时测试','最近调用~刚刚~林一 · 设计环境'],
    pricing:['已上架~05~包含 4 个 64K 以上模型','已下架~01~Cedar Reason','最低输入单价~¥ 0.8~每百万 Tokens'],
    channels:['主线路~01~权重 80','冷却中~01~华南备线','已停用~01~测试线路'],
    vouchers:['可兑换~¥ 50~1 张','累计兑换~¥ 50~1 张','已过期~¥ 100~1 张'],
    planManage:['可选套餐~03~全部为月卡','周期价~¥ 49 起~Lite','历史版本~01~Basic'],
    bills:['已结算~02~余额 · 月卡','尚在预扣~01~RQ-811','已冲正~01~RQ-810'],
    ledger:['充值合计~¥ 200~3 笔订单','已退款~¥ 50~M-0888','可用余额~¥ 286.40~青屿工作室']
  }
  for(const [id,values] of Object.entries(counters)){
    pages[id].body=d('meters wk-short',values.map(v=>stat(...v.split('~'))).join(''))+pages[id].body
  }

  // Editors show the object being changed alongside its controls.
  const input = (name,value,key='',suffix='',type='text') =>
    '<label class="wk-input">'+small(name)+'<span><input type="'+type+'" value="'+value+'" '+(type==='number'?'min="0" step="0.01" ':'')+(key?'data-wk-field="'+key+'"':'')+'>'+suffix+'</span></label>'
  const select = (name,values) => '<label class="wk-input">'+small(name)+'<select>'+split(values).map(v=>'<option>'+v+'</option>').join('')+'</select></label>'
  const check = (txt,yes=true) => '<label class="wk-check"><input type="checkbox" '+(yes?'checked':'')+'>'+txt+'</label>'
  const previewText = (key,txt) => '<span data-wk-output="'+key+'">'+txt+'</span>'
  const editGroup = (n,name,content) => box(d('formhead','<em>'+n+'</em><h3>'+name+'</h3>')+content)
  const sectionList = items => d('checklist',items.map(([label,txt])=>d('proof',icon('check',15)+d('prooftext',strong(label)+small(txt)))).join(''))
  const message = (name,txt) => '<label class="wk-input">'+small(name)+'<textarea rows="3">'+txt+'</textarea></label>'
  const actions = (a,b) => d('actions',a+b)
  const shopWindow = d('shopwindow',tag('SHAN XU　 /　 S-1024')+'<h2>'+previewText('shop','山序器物')+'</h2>'+small('浙江 · 杭州　 /　 家居生活'))
  const shopInfo = grid(input('店铺名称','山序器物','shop')+input('联系电话','138 **** 6231','','','tel')+
    select('主营栏目','家居生活|数码办公|随身好物')+input('所在地','浙江省 · 杭州市'))
  const shopIntro = message('店铺介绍','山序从一张书桌、一盏灯开始，寻找轻松融入日常的家居器物。')
  const notices=sectionList([['等待平台审核','审核期间可回到本页查询进度。'],['开通店铺','通过后，申请账号将成为店主。'],['准备开店','添加员工、发布商品，配置商品价格与库存。']])
  const joinStep = steps('开店资料|平台审核|开通店铺',0)
  const contact = editGroup('01','确认申请人',between(row(d('initial','林')+d('person',strong('林一')+small('U-0024　 ·　 个人账号')))+flag('当前账号'))+
     p('开通后，此账号拥有店铺管理权。请先确认所用账号。'))
  const joinPanel = editGroup('02','店铺资料',shopInfo+shopIntro+hr+
    check('我确认填写的店铺资料真实、有效。')+actions(rel('shops','查看已有店铺'),btn('提交入驻申请','reviewing')))
  const joinPreview=box(head('店铺预览',tag('PREVIEW'))+shopWindow+hr+notices)
  pages.join.body=joinStep+splitView(contact+joinPanel,joinPreview)
  pages.reviewing.body=steps('开店资料|平台审核|开通店铺',1)+splitView(
    box(head('入驻申请 A-1208',flag('审核中'))+shopWindow+hr+stack(items('申请人~林一　/　U-0024|联系方式~138 **** 6231|提交时间~2026.12.15　10:24'))),
    box(head('申请进度')+timeline('申请资料已提交~12 月 15 日　10:24|进入平台审核~请保持联系电话畅通|审核通过后开店~完成后可进入店铺管理')+hr+btn('刷新进度','shops')))
  pages.rejected.body=splitView(box(head('需要核实联系电话',flag('已退回'))+p('申请编号 A-1208　·　平台未能接通预留号码，请确认联系方式。')+shopInfo+shopIntro+hr+
    actions(ghost('取消','shops'),btn('重新提交','reviewing'))),joinPreview)
  pages.onBehalf.body=tabs('本人申请:join|为商家提交',1)+splitView(
    editGroup('01','商家账号',grid(input('商家账号','U-0024')+input('经办人员','陈禾'))+p('店主权限归属商家账号。此次操作会记入申请记录。'))+
    editGroup('02','代填资料',shopInfo+shopIntro+hr+btn('代为提交申请','applications')),joinPreview)
  pages.approve.body=splitView(
    box(head('申请 A-1208',flag('待审核'))+shopWindow+hr+stack(items('申请人~林一　/　U-0024|提交方式~本人申请|联系电话~138 **** 6231|申请时间~2026.12.15　10:24'))+
      hr+sub('店铺介绍')+p('山序从一张书桌、一盏灯开始，寻找轻松融入日常的家居器物。')),
    box(head('审核清单',tag('A-1208'))+stack(check('店名与经营内容一致')+check('已确认预留电话')+check('店铺归属账号正确'))+
      hr+message('审核意见 · 退回时必填','申请资料已核对，联系电话有效。')+small('通过后将为林一创建「山序器物」并授予店主权限。')+
      actions(ghost('退回修改','applications'),btn('通过并开店','applications')))+
    box(head('流转记录')+timeline('陈禾　打开申请~12.15　10:30|林一　提交申请~12.15　10:24')))
  pages.edit.body=splitView(
    editGroup('01','商品信息',grid(input('商品名称','蘑菇桌灯','product')+select('商品栏目','家居生活 / 灯具|家居生活 / 家具|家居生活 / 水具')+
      input('商品编码','LT-028','sku')+select('商品类型','实体商品|AI 余额充值|订阅月卡')))+
    editGroup('02','规格、库存与价格',grid(input('颜色','樱桃红','color')+input('灯罩直径','28','size','cm','number')+input('含税售价','399.00','price','元','number')+
      input('可售库存','36','stock','件','number'))+hr+select('配送模板','标准配送 · 杭州仓|指定地区包邮|按重量计费'))+
    editGroup('03','图文介绍',message('商品描述','直径 28 cm 的半球形灯罩收束光线，弧形底座稳稳落在桌角。')+
      actions(ghost('保存草稿','products'),btn('预览并送审','preview'))),
    box(head('商品卡预览',rel('product','查看详情'))+pic(0)+d('previewcopy',between(sub(previewText('product','蘑菇桌灯'))+
      strong('¥ '+previewText('price','399.00')))+small(previewText('color','樱桃红')+'　·　'+previewText('size','28')+' cm　 /　 库存 '+previewText('stock','36')))+
      hr+sub('商品相册')+p('首张图片会同步至店铺和商品列表。')+row(pic(0,'thumb')+d('thumbshot','')+d('thumbshot wk-detail',pic(0))))+
    box(head('审核前检查')+sectionList([['基础信息齐全','已选择商品栏目及类型'],['售价与库存已填写','提交后请等待平台发布'],['已关联配送模板','标准配送 · 杭州仓']])))
  pages.planNew.body=splitView(
    editGroup('01','套餐与周期',grid(input('套餐名称','Studio Plus','plan')+input('每期售价','129','planPrice','元','number')+
      input('计费周期','30','days','天','number')+select('抵扣顺序','优先使用月卡|优先使用余额')))+
    editGroup('02','额度与使用范围',grid(input('每 5 小时额度','30','hour','元','number')+input('每周额度','120','week','元','number')+
      input('每期额度','400','period','元','number')+select('覆盖范围','指定模型|全部已上架模型'))+hr+
      grid(modelNames.slice(0,5).map((m,i)=>check(m,i===0||i===2)).join(''))+p('未选模型按余额计费，已停用的模型不参与新套餐。')+
      actions(ghost('取消','planManage'),btn('保存并启用','planManage'))),
    box(head('套餐预览',tag('LIVE'))+d('planface',tag('MY MARKET　 /　 AI')+'<h2>'+previewText('plan','Studio Plus')+'</h2>'+
      '<b>¥ '+previewText('planPrice','129')+'</b>　 /　'+previewText('days','30')+' 天')+
      stack([['每 5 小时','hour',30],['每周','week',120],['每期','period',400]].map(([txt,key,val])=>between(txt+strong('¥ '+previewText(key,val)))).join(''))+hr+
      small('每次调用同时受到短时、每周及周期额度限制。')+p('当前在售 3 种套餐。更新价格时请新建版本，保留原订阅记录。')))
  const channelTable=data('搜索模型映射','本地模型|上游模型|输入成本|输出成本|毛利率','Atlas Pro|atlas-pro|¥ 1.20|¥ 4.80|40%;Cedar Code|cedar-code|¥ 2.10|¥ 8.40|30%')
  pages.channelEdit.body=splitView(
    editGroup('01','连接信息',grid(input('显示名称','华东主线路')+input('固定标识','CN-01')+select('协议','OpenAI 兼容|自定义')+select('线路状态','启用|停用'))+
      input('上游地址','https://api.example.com')+field('调用凭证 · 演示模式','••••••••　已配置')+
      hr+actions(ghost('取消','channels'),btn('保存配置','channels'))),
    box(head('路由分配',flag('健康'))+input('当前权重','80','weight','','number')+
      d('weight',between('华东主线路'+strong(previewText('weight','80')))+progress(80)+between('华南备线'+strong('20'))+progress(20))+
      hr+stack(items('探测耗时~183 ms|连续失败~0|最近探测~18:30:12'))+p('权重用于同一模型的可用线路之间。')+rel('providers','查看熔断观测')))+
    head('模型映射',btn('探测并导入模型','importModels'))+p('下表列出两条映射示例。输入、输出成本均按每百万 Tokens 计价。')+channelTable
  pages.trace.body=splitView(
    box(head('C-128　 /　 提交售后',flag('执行成功'))+
      d('trace',timeline('读取订单项　·　只读~19:29:49　订单 M-1028 所属用户与当前身份一致|生成操作预览~19:29:51　展示商品数量、申请金额和退款去向|林一确认提交~19:30:02　确认内容匹配本次预览|执行写入~19:30:03　已创建售后请求 R-632|返回申请结果~19:30:03　等待商家处理'))+
      hr+rel('audit','返回审计记录')),
    detail('执行范围','操作者~林一　/　U-0024|工作空间~青屿工作室|客服模型~Atlas Pro|操作类型~写入 · 已确认')+
    box(head('确认内容')+product(0)+hr+stack(items('件数~1|申请额~¥ 369.00|退款去向~原支付方式'))+hr+small('已提交售后申请，尚未执行退款。')+p('后续退款结果以售后单为准。')))
  window.officeModel = function(i){
    const name=modelNames[i],size=[128,64,128,32,64,128][i]
    const single=modelPrices[i]
    const price=(single[0]*1000+single[1]*500)/1e6
    return d('page',d('modelcover wk-i'+i,engraving(i)+d('modelname',tag(types[i]+'　/　'+size+'K')+'<h2>'+name+'</h2>'+p(notes[i]))+
      btn('开始对话','console'))+
      splitView(box(head('调用单价',small('人民币 / 百万 Tokens'))+
        d('meters',stat('输入','¥ '+single[0].toFixed(2))+stat('输出','¥ '+single[1].toFixed(2)))+
        hr+sub('单次成本估算')+p('以 1,000 个输入和 500 个输出 Tokens 为例。')+
        between('预计消费'+strong('¥ '+price.toFixed(5)))+hr+rel('usage','核对实际用量')),
      detail('接入信息','模型标识~'+name.toLowerCase().replace(' ','-')+'|上下文~'+size+'K|流式输出~支持|协议~OpenAI 兼容',btn('接入 API','access'))+
        box(head('当前工作空间')+p('青屿工作室　/　Studio 月卡')+rel('plans','查看适用范围'))))
  }
  pages.model.body=window.officeModel(0)
  document.addEventListener('input',e=>{
    const key=e.target.dataset.wkField
    if(!key)return
    const area=e.target.closest('main')
    const value=e.target.value.trim()
    area.querySelectorAll('[data-wk-output]').forEach(node=>{
      if(node.dataset.wkOutput===key)node.textContent=value||'—'
    })
    if(key==='weight'){
      const w=Math.max(0,Number(value)||0)
      const portion=100*w/(w+20)
      area.querySelectorAll('.wk-weight .bar i').forEach((bar,i)=>bar.style.width=(i?100-portion:portion)+'%')
    }
  })

  pages.preview.body = preview+head('提交前检查')+detail('发布资料','主图与文字~已填写|价格与规格~已确认|发货地~浙江 · 杭州|运费规则~标准配送')
  pages.ship.body += detail('出库核对','商品编码~LT-028|待发数量~1 件|发货仓~杭州 · 一号仓|包裹状态~等待揽收')
  pages.stock.body += head('近期变动',rel('movements','全部流水')) + table('时间|动作|关联单号|数量|变更后可售','12.15 16:21|预留|M-1028|−1|36;12.15 14:32|释放|M-1020|＋1|37')
  pages.fulfill.body += splitView(detail('异常核查','待核对~1 笔|任务~F-102 · 订阅发放|原引用~grant-1027-1',rel('unknown','核对下游结果')),detail('失败重试','待重试~3 笔|最近失败~计费服务暂不可用|任务~F-103',rel('retry','查看重试记录')))
  pages.audit.body += splitView(detail('最近一次确认','会话~C-128|对象~M-1028|操作~提交售后|结果~已提交',rel('trace','查看执行追踪')),detail('风险复核','对象~退款操作|租户~纸上集|用户确认~未确认|处理~已拦截',rel('cs','客服设置')))
  pages.providers.body = splitView(states,detail('华南备线','当前状态~冷却中|最近失败~18:30:12|连续失败~3 次|下次探测~28 秒后',rel('channels','查看线路')))+pages.providers.body
  pages.campaigns.body = splitView(cover,detail('冬夜限时购','分配编号~F-015|商品~蘑菇桌灯|活动价~¥ 299|时段~20:00 — 21:00',rel('reservations','查看占用')))+pages.campaigns.body
  pages.wallet.body += head('最近变动',rel('ledger','全部流水'))+ledger
  pages.pricing.body += detail('定价示例　 /　 Atlas Pro','计价单位~每百万 Tokens|输入单价~¥ 2.00|输出单价~¥ 8.00|样例用量~输入 1,000 · 输出 500|样例费用~¥ 0.006',rel('modelEdit','编辑模型'))
  pages.modelEdit.body += detail('渠道成本　 /　 华东主线路','输入成本~¥ 1.20|输出成本~¥ 4.80|预估毛利率~40%',rel('channelEdit','查看模型映射'))

  // Search the rows actually displayed on the artboard. No network requests.
  const searchable=['products','shopOrders','bills','audit']
  for(const page of Object.values(pages)){
    if(page.role<1||page.role>4||['feedback','reply','moderation'].includes(page.id))continue
    page.body=page.body.replace(/<div class="filters"><div class="input">(<svg.*?<\/svg>)([^<]+)<\/div>/g,(_,svg,txt)=>
      '<div class="filters"><label class="input">'+svg+'<input type="search" class="wk-search" placeholder="'+txt+'" aria-label="搜索'+txt+'"></label>')
    if(searchable.includes(page.id)){
      page.body = page.body.replace(/<div class="tabs">.*?<\/div>/,tabs=>tabs.replace(/<span class="(.*?)">(.*?)<\/span>/g,(_,on,txt)=>'<button type="button" class="wk-filter '+on+'">'+txt+'</button>'))
    }
  }
  function filterRows(table){
    const term = table.querySelector('.wk-search')?.value.trim().toLowerCase()||''
    const tab = table.closest('main').querySelector('.wk-filter.active')?.textContent||''
    const rows = [...table.querySelectorAll('tbody tr')]
    let visible=0
    for(const r of rows){
      const criteria = {'审核中':'待审核','高风险':'已拦截','异常':'已过期|已拦截'}[tab]||tab
      const matches = tab.startsWith('全部')||criteria.split('|').some(k=>r.textContent.includes(k))
      r.hidden=!(matches&&r.textContent.toLowerCase().includes(term))
      if(!r.hidden)visible++
    }
    const count = table.querySelector(':scope > .between:last-child small')
    if(count)count.textContent=visible?'共 '+visible+' 条记录':'没有匹配记录，请调整筛选条件。'
  }
  document.addEventListener('input',e=>{
    if(e.target.matches('.office .wk-search'))filterRows(e.target.closest('.data'))
  })
  document.addEventListener('click',async e=>{
    const key=e.target.closest('[data-wk-action]')
    if(key){
      key.parentElement.querySelectorAll('button').forEach(k=>k.setAttribute('aria-pressed',String(k===key)))
      controls[key.dataset.wkAction](key.closest('.wk-page'),Number(key.dataset.value))
    }
    const tab=e.target.closest('.wk-filter')
    if(tab){
      tab.parentElement.querySelectorAll('button').forEach(k=>k.classList.toggle('active',k===tab))
      filterRows(tab.closest('main').querySelector('.data'))
    }
    const copy=e.target.closest('.wk-copy')
    if(copy){
      const txt=[...copy.parentElement.querySelectorAll('.wk-sentence')].map(n=>n.lastChild.textContent).join('\n')
      try{await navigator.clipboard.writeText(txt);copy.textContent='已复制'}catch{copy.textContent='请选择文字手动复制'}
    }
  })
})()
