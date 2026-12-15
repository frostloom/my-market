// My Market · 买家实拍、个人评价、商家回复、审核工作台
;(() => {
  const records = [
    {name:'沈知秋',place:'杭州',date:'12.12',days:21,n:5,photos:[0,1],likes:32,tags:['光线柔和','颜色好看'],
     copy:'起初怕红色太抢眼，放到家里才发现，它在白天和夜里是两种颜色。白天偏樱桃，开灯后就成了很深的酒红。光落在桌面上，坐在对面也看不到刺眼的灯泡。',
     reply:'谢谢你把一天里的两种红都拍了下来。我们也喜欢日落前的那一小会儿，漆面还映着窗，灯下已经亮了。'},
    {name:'松间',place:'上海',date:'12.10',days:9,n:4,photos:[3],likes:19,tags:['尺寸参考','光线柔和'],
     copy:'给同样用窄书桌的朋友一个参考，我的桌面进深 50 厘米，放下灯，前面刚好够摊开一本手帐。灯罩比想象中宽，靠墙要留点距离。底座倒是很稳。'},
    {name:'林一',place:'杭州',date:'12.08',days:32,n:5,photos:[2],likes:16,tags:['做工细致','颜色好看'],
     copy:'用了一个月，最喜欢的是灯罩边缘那道细细的反光。底座贴了软垫，挪动时不会在木头上留下痕迹。亮面会沾指纹，平时用干布擦一下就好了。',
     reply:'谢谢你留意到底座的细节。擦拭前记得先断电，等灯罩冷却后再轻轻擦拭。'},
    {name:'俞和',place:'成都',date:'12.05',days:12,n:5,photos:[4],likes:12,tags:['尺寸参考','做工细致'],
     copy:'换了好几次位置，最后还是放在客厅这一角。原本担心底座太轻，开箱拿起来比照片里看着扎实，线也够长。'},
    {name:'夏予',place:'福州',date:'12.01',days:6,n:5,photos:[5],likes:8,tags:['光线柔和','颜色好看'],
     copy:'关掉房顶的大灯，留这一盏就够了。深红色和家里常用的浅木色很合拍。包装里灯罩和底座分开固定，拆出来没有磕碰。'},
    {name:'方小川',place:'天津',date:'11.29',days:3,n:3,photos:[],likes:6,tags:['尺寸参考'],
     copy:'样子很喜欢，不过光比较集中，只适合照亮手边一小块。原来想用来照整张工作台，还是得再配一盏灯。'},
    {name:'张可',place:'南京',date:'12.15',days:4,n:4,photos:[],likes:3,tags:['清洁保养'],sku:2,
     copy:'杯口很薄，端起来倒是很稳。每天早上都用它做一小杯拿铁，杯底剩下的咖啡渍有点难洗，能放进洗碗机吗？'}
  ]
  const ink = { up:'M7 20H3V10h4m0 10h11l3-8q.6-3-2-3h-5l1-5q0-2-2-2l-6 9z',camera:'M2 7h5l2-3h6l2 3h5v13H2z M16 13a4 4 0 1 1-8 0a4 4 0 1 1 8 0',arrow:'M4 12h16m-6-6 6 6-6 6',back:'M20 12H4m6-6-6 6 6 6',cross:'m6 6 12 12M18 6 6 18',check:'m5 12 4 4L19 6',verified:'M12 2 4 5v6q0 6 8 11 8-5 8-11V5z M8 11l3 3 5-5',lower:'m6 9 6 6 6-6',out:'M5 19 19 5M6 5h13v13',pen:'m4 16 12-12q2-2 4 0t0 4L8 20l-5 1zM14 6l4 4',plus:'M4 12h16M12 4v16'}
  const iconRv = (k,size=16) => '<svg width="'+size+'" height="'+size+'" viewBox="0 0 24 24" stroke="currentColor" stroke-width="1.55" stroke-linecap="round" stroke-linejoin="round" fill="none" aria-hidden="true"><path d="'+ink[k]+'"/></svg>'
  const star = on => '<svg width="18" height="18" viewBox="0 0 24 24" fill="'+(on?'currentColor':'#ddd8ce')+'" aria-hidden="true"><path d="M12 1.6l3.2 6.7 7.5 1-5.4 5.2 1.3 7.5L12 18.45 5.4 22l1.3-7.5-5.4-5.2 7.5-1z"/></svg>'
  const ratings = n => '<span class="rv-stars" role="img" aria-label="'+n+' 星">'+Array.from({length:5},(_,i)=>star(i<n)).join('')+'</span>'
  const el=(cls,html)=>'<div class="rv-'+cls+'">'+html+'</div>'
  const esc = x => String(x).replaceAll('&','&amp;').replaceAll('<','&lt;').replaceAll('>','&gt;').replaceAll('"','&quot;')
  const ctl=(id,html,c='',attr='')=>'<button type="button" class="rv-'+(c||'text')+'" data-rv="'+id+'" '+attr+'>'+html+'</button>'
  const jump=(id,html,c='text')=>'<a class="rv-'+c+'" href="#'+id+'">'+html+'</a>'
  const lineRv=x=>el('line',x)
  const hint=x=>'<span class="rv-muted">'+x+'</span>'
  const folio=x=>'<span class="rv-folio">'+x+'</span>'
  const headline=(title,folioText,action='')=>el('head',el('headcopy','<h1>'+title+'</h1>'+folio(folioText))+action)
  const tile=(i,cls='')=>'<span class="rv-photo '+cls+'" style="background-position:'+(i%3*50)+'% '+(i<3?0:100)+'%"></span>'
  const photo=(i,extra='')=>ctl('photo:'+i,tile(i)+extra,'shot','aria-label="放大实拍照片 '+(i+1)+'"')
  const skuLink=(sku=0,label='')=>jump(sku?'product/'+sku:'product',pic(sku,'thumb')+el('sku-copy','<b>'+goods[sku]+'</b>'+hint(specs[sku]))+label+iconRv('out'),'sku')
  const byline=(obj,i)=>el('byline','<span class="rv-avatar rv-color'+(i%4)+'">'+obj.name[0]+'</span>'+el('bycopy','<b>'+obj.name+'</b>'+hint(obj.place+'　·　购入 '+obj.days+' 天后评价'))+el('verified',iconRv('verified',15)+' 已购'))
  const distribution=()=>el('score',el('overall','<span>4.9</span>'+ratings(5)+hint('86 条已购评价'))+el('bars',[79,6,1,0,0].map((n,i)=>'<div><span>'+(5-i)+'</span>'+star(true)+'<i><b style="width:'+n/86*100+'%"></b></i><span>'+n+'</span></div>').join('')))
  const replyBody=x=>el('response','<b>山序器物</b>'+hint('店铺回复')+'<p>'+esc(x)+'</p>')
  const imagesBy=x=>x.photos.length?el('shots',x.photos.map(i=>photo(i)).join('')):''
  const like=(i,x)=>ctl('like:'+i,iconRv('up')+(x.liked?'已赞同 ':'有帮助 ')+(x.likes+Number(!!x.liked)),'helpful','aria-pressed="'+!!x.liked+'"')
  function post(i,self=false){
    const x=records[i]
    return el('post',el('author',byline(x,i)+hint('2026.'+x.date+'　 /　 樱桃红 · 28 cm'))+el('message',
      lineRv(ratings(x.n)+hint(x.tags.join('　·　')))+'<p>'+x.copy+'</p>'+imagesBy(x)+(x.reply?replyBody(x.reply):'')+
      lineRv(self ? jump('product','商品详情 '+iconRv('out'))+jump('removeReview','删除评价') :like(i,x)+jump('report','举报','muted'))))
  }
  function excerpt(){
    return el('shell rv-excerpt',el('head',el('headcopy','<h2>买家评价</h2>'+folio('Reviews'))+jump('ratings','查看全部 86 条 '+iconRv('arrow'),'go'))+
      el('curated',distribution()+el('selected',post(0)+post(1))))
  }
  window.reviewExcerpt=excerpt
  const filters=['全部评价','有图','光线柔和','颜色好看','做工细致','尺寸参考','中差评']
  let filter=0, oldFirst=false
  function filtered(){
    const ids=records.slice(0,6).map((x,i)=>i).filter(i=>{
      const x=records[i]
      return filter===0|| (filter===1&&x.photos.length) || (filter===6&&x.n<=3) || x.tags.includes(filters[filter])
    })
    if(oldFirst)ids.reverse()
    return el('filter',el('chips',filters.map((name,i)=>ctl('tag:'+i,name,'chip','aria-pressed="'+(filter===i)+'"')).join(''))+
      ctl('reverse',(oldFirst?'最早发布':'最新发布')+iconRv('lower')))+el('feed',ids.map(i=>post(i)).join(''))+
      el('ending',hint('精选评价已展示完毕')+jump('product','返回商品详情 '+iconRv('arrow')))
  }
  function buyer(){
    return el('shell rv-buyer',el('crumb',jump('home','商城')+'<i>/</i>'+jump('product','蘑菇桌灯')+'<i>/</i> 买家评价')+
      headline('买家评价','Reviews',skuLink())+
      el('summary',distribution()+el('album',[0,1,2,3,4].map(i=>photo(i,i===4?'<span>'+iconRv('camera',20)+'<b>全部 6 张</b></span>':'')).join('')))+
      el('results',filtered()))
  }
  const gallery=document.createElement('dialog')
  gallery.className='rv-viewer'
  gallery.ariaLabel='买家实拍'
  document.body.appendChild(gallery)
  let activePhoto=0
  function showPhoto(i){
    activePhoto=(i+6)%6
    const x=records.find(r=>r.photos.includes(activePhoto))
    gallery.innerHTML=el('shell rv-lightbox',el('photo-stage',tile(activePhoto)+ctl('prevPhoto',iconRv('back',22),'previous','aria-label="上一张"')+ctl('nextPhoto',iconRv('arrow',22),'next','aria-label="下一张"'))+el('photo-meta',
      lineRv(folio('0'+(activePhoto+1)+'　 /　 06')+ctl('exitPhoto',iconRv('cross',22),'x','aria-label="关闭"'))+byline(x,records.indexOf(x))+ratings(x.n)+
      '<p>'+x.copy+'</p>'+el('filmstrip',[0,1,2,3,4,5].map(i=>photo(i)).join(''))))
    if(!gallery.open)gallery.showModal()
    gallery.querySelector('.rv-x').focus({preventScroll:true})
  }
  gallery.addEventListener('keydown',e=>{
    if(e.key==='ArrowLeft'||e.key==='ArrowRight'){
      e.stopPropagation();e.preventDefault();showPhoto(activePhoto+(e.key==='ArrowRight'?1:-1))
    }
  })
  gallery.addEventListener('click',e=>{if(e.target===gallery)gallery.close()})

  let deleted=false, submitted=false, personalFilter=0
  const draft={sku:2,n:5,copy:'早晨用它喝一小杯拿铁，容量刚好。杯柄的弧度很舒服，连着底碟一起端回书桌也很稳。',photos:[],tags:new Set(['手感舒适']),anon:false}
  let saved=false
  function personal(){
    const mine=deleted?'':el('my-post',skuLink()+post(2,true))
    const draftView=el('task',skuLink(draft.sku)+el('task-copy','<b>'+ (submitted?'评价审核中':saved?'继续上次的草稿':'还有一件商品待评价')+'</b>'+hint('山序器物　·　'+(draft.sku?'M-1006':'M-1028')))+(submitted?ratings(draft.n):jump('write','写评价 '+iconRv('pen'),'primary')))+
      (submitted?el('pending','<p>'+esc(draft.copy)+'</p>'+uploadPreview(false)+hint('审核通过后会显示在商品详情页。')):'')
    const tabs=['全部','待评价','审核中','已发布'].map((x,i)=>ctl('myFilter:'+i,x,'chip','aria-pressed="'+(personalFilter===i)+'"')).join('')
    const body=(personalFilter===0||personalFilter===(submitted?2:1)?draftView:'')+(personalFilter===0||personalFilter===3?mine:'')
    return el('shell rv-personal',headline('我的评价','My reviews',jump('orders','全部订单 '+iconRv('arrow')))+el('chips',tabs)+(body||el('ending','当前分类还没有评价'+jump('orders','查看已购商品 '+iconRv('arrow')))))
  }
  function removeView(){
    return el('shell rv-delete',headline('删除这条评价？','')+skuLink()+'<p>删除后，评价、实拍照片和店铺回复将从商品页一并移除，且无法恢复。</p>'+el('evidence',ratings(5)+'<p>'+records[2].copy+'</p>'+imagesBy(records[2]))+lineRv(jump('reviews','保留评价','ghost')+ctl('delete','确认删除','primary')))
  }
  const moods=['','很失望','不满意','一般','满意','很满意']
  function starsInput(){
    return el('bigstars',[1,2,3,4,5].map(i=>ctl('star:'+i,star(i<=draft.n),'star','aria-label="'+i+' 星" aria-pressed="'+(i===draft.n)+'"')).join(''))+'<b>'+moods[draft.n]+'</b>'
  }
  function uploadPreview(canDelete=true){
    const tiles=draft.photos.map((url,i)=>'<div><img alt="上传的实拍 '+(i+1)+'" src="'+url+'">'+(canDelete?ctl('drop:'+i,iconRv('cross'),'drop','aria-label="移除这张照片"'):'')+'</div>').join('')
    return el('upload',tiles+(canDelete&&draft.photos.length<6?'<label>'+iconRv('camera',25)+'<span>添加实拍</span><input type="file" accept="image/jpeg,image/png,image/webp" multiple aria-label="添加实拍"></label>':''))
  }
  function editor(){
    const product=goods[draft.sku],which=draft.sku?'M-1006':'M-1028', tags=draft.sku?['手感舒适','釉色自然','容量合适','容易清洁']:['光线柔和','颜色好看','做工细致','尺寸合适']
    return el('shell rv-editor',headline('写下使用感受','Your review',jump('reviews','我的评价 '+iconRv('arrow')))+el('editor-cols',
      el('order',pic(draft.sku)+el('order-caption',hint('山序器物　 /　 '+which)+'<h2>'+product+'</h2>'+hint(specs[draft.sku])) )+
      el('article',lineRv('<b>商品评分</b>'+hint('已验证购买'))+el('pickstars',starsInput())+el('chips',tags.map(x=>ctl('keyword:'+x,x,'chip','aria-pressed="'+draft.tags.has(x)+'"')).join(''))+
      '<label for="rv-compose">使用体验</label><textarea id="rv-compose" maxlength="500" placeholder="讲讲实物和预期有什么不同，或分享使用中的细节。">'+esc(draft.copy)+'</textarea>'+
      lineRv(hint('分享感受时，请避免透露个人信息。')+'<span class="rv-count">'+draft.copy.length+' / 500</span>')+
      el('photo-label','<b>晒出实拍</b>'+hint('选填，最多 6 张'))+el('upload-wrap',uploadPreview())+
      '<label class="rv-privacy"><input type="checkbox" '+(draft.anon?'checked':'')+'> 匿名发表</label>'+
      el('notice','')+el('buttons',ctl('save','保存草稿','ghost')+ctl('submit','提交评价 '+iconRv('arrow'),'primary')))))
  }
  let current=6,merchantFilter=0
  let response='谢谢你喜欢这只杯子。建议使用软海绵手洗，咖啡渍可以先用温水浸泡，再轻轻擦去。'
  const storeRecords=[6,1,0,2,4]
  function merchant(){
    const tabs=['全部','待回复','已回复','低于 5 星'].map((x,i)=>ctl('sellerFilter:'+i,x,'chip','aria-pressed="'+(merchantFilter===i)+'"')).join('')
    const items=storeRecords.filter(i=>!merchantFilter||[false,!records[i].reply,!!records[i].reply,records[i].n<5][merchantFilter]).map(i=>{
      const x=records[i]
      return el('seller-row',el('seller-source',skuLink(x.sku)+hint('2026.'+x.date+'　 /　 V-29'+i))+el('seller-msg',lineRv(byline(x,i)+ratings(x.n))+'<p>'+x.copy+'</p>'+imagesBy(x)+(x.reply?replyBody(x.reply):''))+ctl('respond:'+i,x.reply?'编辑回复':'回复评价',x.reply?'ghost':'primary'))
    }).join('')
    const left=storeRecords.filter(i=>!records[i].reply).length
    return el('shell rv-seller',headline('店铺评价','Customer care',jump('ratings','买家视角 '+iconRv('out')))+el('mini-metrics',[['近 30 天评分','4.9',ratings(5)],['新增评价','128','近 30 天'],['今日待回复',left,'当前筛选范围']].map(x=>el('metric',hint(x[0])+'<b>'+x[1]+'</b>'+hint(x[2]))).join(''))+el('chips',tabs)+ (items||el('ending','已回复所有评价')))
  }
  function reply(){
    const x=records[current]
    return el('shell rv-reply',headline('公开回复','Reply',jump('feedback','返回店铺评价 '+iconRv('back')))+el('reply-columns',el('context',skuLink(x.sku)+el('quote',byline(x,current)+ratings(x.n)+'<p>'+x.copy+'</p>'+imagesBy(x)+hint('2026.'+x.date+'　/　V-29'+current)))+
      el('article',lineRv('<b>以「山序器物」的身份回复</b>'+hint('买家可见'))+'<textarea id="rv-response" aria-label="商家回复" maxlength="300" placeholder="回复买家的问题，或补充使用建议。">'+esc(response)+'</textarea>'+
      lineRv(hint('请勿公开买家个人信息。')+'<span class="rv-count">'+response.length+' / 300</span>')+
      el('live',replyBody(response||'回复预览'))+el('notice','')+el('buttons',jump('feedback','取消','ghost')+ctl('publish','发布回复','primary')))))
  }
  const queue=[3,6,5]
  let checked=3, reviewed=[]
  function moderate(){
    const x=records[checked]
    const left=queue.map(i=>ctl('queue:'+i,pic(records[i].sku||0,'thumb')+el('queue-copy','<b>'+records[i].name+'</b>'+hint(goods[records[i].sku||0])+
      '<span>V-31'+i+'</span>')+iconRv('arrow'),'queue-item','aria-pressed="'+(i===checked)+'"')).join('')
    const detail=x?el('evidence',lineRv(byline(x,checked)+ratings(x.n))+'<p>'+x.copy+'</p>'+imagesBy(x)+hint('V-31'+checked+'　·　已签收　·　首次提交'))+
      el('article','<label for="rv-reason">审核备注</label><textarea id="rv-reason" maxlength="200" placeholder="驳回或隐藏时请填写具体原因。"></textarea>'+hint('处理人　陈禾　 /　 备注将写入审核记录')+el('notice','')+
      el('buttons',ctl('verdict:驳回','驳回','ghost')+ctl('verdict:隐藏','隐藏','ghost')+ctl('verdict:通过','审核通过 '+iconRv('check'),'primary'))):el('ending','审核队列已清空')
    return el('shell rv-moderation',headline('评价审核','Moderation',hint('山序器物　·　按提交时间排序'))+el('moderation-cols',el('queue','<b>待审核　'+queue.length+'</b>'+left+(reviewed.length?'<b>本轮已处理</b>'+reviewed.map(v=>hint(v)).join(''):''))+el('review-case',detail)))
  }
  const views={ratings:buyer,reviews:personal,write:editor,removeReview:removeView,feedback:merchant,reply,moderation:moderate}
  function refresh(id,here=false){
    pages[id].body=views[id]()
    pages[id].mode='wide'
    if(here){const root=document.querySelector('#screen .rv-shell');if(root)root.outerHTML=pages[id].body}
  }
  Object.keys(views).forEach(id=>refresh(id))

  document.addEventListener('click',e=>{
    const button=e.target.closest('[data-rv]')
    if(!button)return
    const [key,arg]=button.dataset.rv.split(':'),idx=Number(arg)
    const shell=button.closest('.rv-shell'),set=(selector,html)=>shell.querySelector(selector).innerHTML=html
    switch(key){
      case 'tag':case 'reverse':
        if(key==='tag')filter=idx;else oldFirst=!oldFirst
        set('.rv-results',filtered());refresh('ratings');break
      case 'photo':showPhoto(idx);break
      case 'prevPhoto':showPhoto(activePhoto-1);break
      case 'nextPhoto':showPhoto(activePhoto+1);break
      case 'exitPhoto':gallery.close();break
      case 'like':
        records[idx].liked=!records[idx].liked
        button.outerHTML=like(idx,records[idx]);refresh('ratings');break
      case 'myFilter':personalFilter=idx;refresh('reviews',true);break
      case 'star':draft.n=idx;set('.rv-pickstars',starsInput());break
      case 'keyword':
        if(draft.tags.has(arg)) draft.tags.delete(arg); else draft.tags.add(arg)
        button.setAttribute('aria-pressed',draft.tags.has(arg));break
      case 'drop':
        URL.revokeObjectURL(draft.photos[idx]);draft.photos.splice(idx,1)
        set('.rv-upload-wrap',uploadPreview());break
      case 'save':
        saved=true;refresh('write');refresh('reviews')
        set('.rv-notice','已暂存草稿，刷新页面后清除。');break
      case 'submit':
        if(!draft.copy.trim()){set('.rv-notice','请先写下使用感受。');break}
        submitted=true;personalFilter=2;refresh('reviews');location.hash='reviews';break
      case 'delete':
        deleted=true;personalFilter=0;refresh('reviews');location.hash='reviews';break
      case 'sellerFilter':merchantFilter=idx;refresh('feedback',true);break
      case 'respond':
        current=idx;response=records[current].reply||'';refresh('reply');location.hash='reply';break
      case 'publish':
        if(!response.trim()){set('.rv-notice','请输入回复内容。');break}
        records[current].reply=response.trim();merchantFilter=2;refresh('feedback');refresh('ratings');refresh('reviews');location.hash='feedback';break
      case 'queue':checked=idx;refresh('moderation',true);break
      case 'verdict':
        if(arg!=='通过'&&!shell.querySelector('#rv-reason').value.trim()){set('.rv-notice','请先填写处理原因。');return}
        reviewed.unshift('V-31'+checked+'　已'+arg);queue.splice(queue.indexOf(checked),1);checked=queue[0];refresh('moderation',true);break
    }
  })
  document.addEventListener('change',e=>{
    const input=e.target
    if(input.matches('.rv-upload input')){
      for(const file of input.files){
        if(draft.photos.length>=6)break
        if(['image/jpeg','image/png','image/webp'].includes(file.type))draft.photos.push(URL.createObjectURL(file))
      }
      input.closest('.rv-upload-wrap').innerHTML=uploadPreview()
    }
    if(input.matches('.rv-privacy input'))draft.anon=input.checked
  })
  document.addEventListener('input',e=>{
    const input=e.target
    if(!input.matches('#rv-compose,#rv-response'))return
    const shell=input.closest('.rv-shell')
    if(input.id==='rv-response'){response=input.value;shell.querySelector('.rv-live').innerHTML=replyBody(response||'回复预览')}
    else draft.copy=input.value
    shell.querySelector('.rv-count').textContent=input.value.length+' / '+input.maxLength
  })
})()
