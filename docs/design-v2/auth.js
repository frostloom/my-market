// 本地视觉样稿使用虚构身份，不收集账号和密码。
;(() => {
  const box=(c,x='')=>'<div class="aid-'+c+'">'+x+'</div>'
  const label=x=>'<span class="aid-label">'+x+'</span>'
  const paragraph=x=>'<p>'+x+'</p>'
  const route=(id,x,c='link')=>'<a class="aid-'+c+'" href="#'+id+'">'+x+'</a>'
  const next=icon('right',17)
  const enter=(id,x)=>route(id,x+'<span>'+next+'</span>','primary')
  const mount=(id,body)=>Object.assign(pages[id],{body:box('root aid-'+id,body),mode:'wide'})
  const badge=(name,letter,sub)=>box('identity','<span>'+letter+'</span>'+box('user','<b>'+name+'</b><small>'+sub+'</small>'))
  const idMenu=(n,name,roleLabel)=>'<button type="button" aria-pressed="'+(n===0)+'" data-aid-id="'+n+'">'+badge(name,name[0],roleLabel)+'<i>'+icon('check',14)+'</i></button>'
  mount('signin',box('signin-cover',label('THE OBJECT SERIES　 /　 01')+box('wordmark','My<i>Market</i>')+route('product','蘑菇桌灯　 /　 Cherry Red '+next,'caption'))+
    box('sign-pane',box('inner',label('MEMBER ACCESS')+'<h1>欢迎回来</h1>'+paragraph('选择一个身份，继续上次的访问。')+
      box('people',idMenu(0,'林一','个人账号　·　青屿工作室')+idMenu(1,'陈禾','运营账号　·　平台运营'))+
      enter('choose','继续登录')+route('home','先逛逛商城','plain')+
      box('auth-note',icon('shield',16)+'由 Keycloak 提供统一身份认证'))))
  const rolesData=[
    ['home','商城','Market','逛选品、管理购买与收藏','bag'],
    ['ai','AI 工作台','Studio','青屿工作室 · 模型、用量与订阅','spark'],
    ['merchant','商家中心','Shop','山序器物 · 商品、订单与售后','shop'],
    ['analytics','平台运营','Operations','经营分析、商家审核与治理','chart'],
    ['overview','AI 管理','Gateway','上游渠道、计费与服务状态','layers']
  ]
  const rolesList=rolesData.map(([routeId,name,en,detail,key],index)=>route(routeId,'<i>0'+(index+1)+'</i>'+icon(key,23)+box('role-copy','<b>'+name+'</b><em>'+en+'</em><small>'+detail+'</small>')+next,'role')).join('')
  mount('choose',box('role-title',label('MY MARKET　 /　 DIRECTORY')+'<h1>选择入口</h1>'+paragraph('从这里回到你的工作和日常。')+
    box('member',badge('林一','林','个人账号　/　青屿工作室')+route('signin','切换账号')))+box('roles',rolesList))
  for(const [id,code,en,title,detail,go,action,alt,other] of [
    ['timeout','401','Session expired','登录状态已过期','请重新验证身份，继续访问你的订单。','signin','重新登录','home','返回首页'],
    ['forbidden','403','Private access','当前身份无权访问','此页面仅向平台运营成员开放，请切换至已授权的账号。','signin','切换账号','choose','查看可用入口'],
    ['notFound','404','Object not found','这一页已不在原处','链接可能已失效，或商品已下架。换个入口，继续逛逛。','catalog','浏览全部商品','search','搜索商品'],
    ['error','503','Service unavailable','连接暂时中断','商品目录暂时无法加载，已为你保留当前筛选条件。','catalog','重新加载','home','返回首页']
  ]){
    mount(id,box('error-cover',label('MY MARKET　 /　 '+en.toUpperCase())+box('status-code',code)+box('error-body','<h1>'+title+'</h1>'+paragraph(detail)+
      box('actions',enter(go,action)+route(alt,other))))+
      box('error-fine',route('assistant',icon('chat',17)+'联系在线客服')+label('MM　/　'+code)))
  }
  mount('loading',box('load-title',box('load-note',label('COLLECTION　 /　 01')+'<h1>全部商品</h1>')+
    '<span role="status"><i class="aid-spinner"></i>正在加载商品…</span>')+
    box('load-links',['全部','家居生活','数码办公','随身好物','AI 权益'].map((n,i)=>route(['catalog','category','catalog','catalog','digital'][i],n)).join(''))+
    box('load-grid',box('load-cell','<i></i><i></i><i></i>').repeat(8))+route('catalog','查看加载结果 '+next))
  const toast=(type,headline,sub,key)=>box('toast aid-'+type,icon(key,20)+box('toast-copy','<b>'+headline+'</b><small>'+sub+'</small>')+
    '<button type="button" data-aid-dismiss aria-label="关闭提示">×</button>')
  mount('feedbackStates',box('feedback-title',label('SHOP　 /　 APPLICATION')+'<h1>入驻资料</h1>'+paragraph('山序器物　·　申请编号 A-1208'))+
    box('feedback-grid',box('feedback-form',label('01　 /　 CONTACT')+'<h2>联系信息</h2>'+badge('林一','林','店主　·　当前申请人')+
      '<label for="aid-shop">店铺名称</label><input readonly id="aid-shop" value="山序器物">'+
      '<label for="aid-phone">联系电话</label><input type="tel" inputmode="numeric" maxlength="11" autocomplete="off" aria-invalid="true" aria-describedby="aid-problem" id="aid-phone" value="138000">'+
      '<span role="status" id="aid-problem">请填写完整的 11 位手机号码。</span>'+
      box('actions','<button type="button" class="aid-primary" data-aid-submit>提交审核 <span>'+next+'</span></button><button type="button" class="aid-save" data-aid-save>保存草稿</button>'))+
      box('feed-aside',box('toasts',toast('warning','申请尚未提交','请检查联系电话后重试。','pulse')+toast('success','草稿已保存','上次保存于 16:28。','check'))+
        box('empty',label('02　 /　 HISTORY')+box('zero',icon('paper',27))+'<h2>还没有审核记录</h2>'+paragraph('提交申请后，审核进度和修改意见会显示在这里。')))))
  document.addEventListener('click',e=>{
    const el=e.target.closest('[data-aid-id],[data-aid-dismiss],[data-aid-submit],[data-aid-save]')
    if(!el)return
    if(el.hasAttribute('data-aid-id')){
      el.parentNode.querySelectorAll('button').forEach(b=>b.setAttribute('aria-pressed',b===el))
      const ops=el.dataset.aidId==='1'
      document.querySelector('.aid-sign-pane .aid-primary').href=ops?'#analytics':'#choose'
    }
    if(el.hasAttribute('data-aid-dismiss'))el.closest('.aid-toast').remove()
    if(el.hasAttribute('data-aid-save'))document.querySelector('.aid-toasts').innerHTML=toast('success','草稿已暂存','仅在此页预览，刷新后清除。','check')
    if(el.hasAttribute('data-aid-submit')){
      const num=document.querySelector('#aid-phone')
      if(num.getAttribute('aria-invalid')==='false') location.hash='reviewing'
      else {num.focus();document.querySelector('.aid-toasts').innerHTML=toast('warning','申请尚未提交','请检查联系电话后重试。','pulse')}
    }
  })
  document.addEventListener('input',e=>{
    if(e.target.id!=='aid-phone')return
    const valid=/^1\d{10}$/.test(e.target.value)
    e.target.setAttribute('aria-invalid',!valid)
    document.querySelector('#aid-problem').textContent=valid?'手机号码格式正确。':'请填写完整的 11 位手机号码。'
    if(valid)document.querySelector('.aid-warning')?.remove()
  })
})()
