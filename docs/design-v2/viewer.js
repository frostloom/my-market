const all=Object.values(pages), homes=['home','merchant','analytics','ai','overview','signin'], screenEl=document.querySelector('#screen'), rail=document.querySelector('#rail'), modal=document.querySelector('#atlas')
const brand=link('<span>My<i>Market</i></span><sup>®</sup>','home','brand')
const navIcon=x=>/订单|账单|记录|流水|申请/.test(x)?'paper':/店铺|入驻|商家/.test(x)?'shop':/模型|商品|库存|履约/.test(x)?'box':/余额|券|月卡|入账|对账/.test(x)?'wallet':/成员|空间/.test(x)?'user':/消息|评价|对话|审计/.test(x)?'chat':/用量|统计|分析/.test(x)?'chart':/密钥|接入/.test(x)?'key':/运营|活动|调试|观测/.test(x)?'pulse':/审核|治理|仲裁/.test(x)?'shield':/概览|总览/.test(x)?'grid':'layers'
const menu='<a href="#menu" class="mobile" aria-label="导航菜单">'+icon('menu',21)+'</a>'
function render(){
 let [route,item,qty,tone]=location.hash.slice(1).split('/');let pg=pages[route]||pages.home,{id,name,body,action,role:r,base,mode}=pg,idx=all.indexOf(pg),customer=r===0
 screenEl.dataset.id=id
 screenEl.dataset.role=r
 if(id==='product')body=editionDetail(Number(item)||0)
 else if(window.tradeVariant&&['cart','checkout','payment','paid'].includes(id)) body=window.tradeVariant(id,Number(item),body,Number(qty)||1,Number(tone)||0)
 else if(item!==undefined&&id==='model') body=variant(id,Number(item),body)

 document.title=name+' · My Market'
 let content=(mode.includes('wide')?'':div('heading', '<h1>'+name+'</h1>'+row(action)))+body
 let top=editionBar(id,brand,menu)
 if(customer||r===5)screenEl.innerHTML=div('store',top+'<main>'+content+'</main>'+editionFoot(brand))
 else{
 let last='',side=all.filter(x=>x.role===r&&x.id===x.base).map(x=>{let str=x.group!==last?cap(x.group):'';last=x.group;return str+link(icon(navIcon(x.name))+x.name,x.id,base===x.id?'on':'')}).join('')
 const identity=['','山序器物','平台运营','青屿工作室','AI 管理'][r]
 screenEl.innerHTML=div('office','<aside>'+brand+link(icon(['','shop','shield','layers','spark'][r])+identity+'　⌄',['','shops','choose','workspace','choose'][r],'switch')+side+'</aside>'+div('work',div('barTop',row(menu+muted(roles[r])+muted('/')+link(pages[base].name,base))+row(link(icon('bag'),'home')+link(icon('chat'),r===4?'agent':r===1?'inbox':'assistant')+link(r%2?'林':'陈','choose','avatar')))+'<main>'+content+'</main>'))}
 rail.innerHTML=link('‹',all[(idx+all.length-1)%all.length].id)+link(icon('grid',14)+' 全站设计　'+(idx+1)+' / '+all.length,'index')+link('›',all[(idx+1)%all.length].id)
 if(modal.open)modal.close()
 scrollTo(0,0);window.editionMount?.(id)
}
function pagePreview(x){
 const thumb=window.mmPreviews?.[x.id]
 return link((thumb?'<img alt="" loading="lazy" src="'+thumb+'">':'')+small(String(all.indexOf(x)+1).padStart(3,'0'))+x.name,x.id)
}
function indexList(search=''){
 let out=roles.map((r,i)=>{let arr=all.filter(x=>x.role===i&&[r,x.group,x.name,x.id].join(' ').toLowerCase().includes(search.toLowerCase()));return arr.length?'<section id="r'+i+'">'+heading(r,small(arr.length+' 张'))+div('catalog',arr.map(pagePreview).join(''))+'</section>':''}).join('')
 modal.querySelector('article').innerHTML=out||p('没有匹配页面。')
}
function showMenu(){
 const pg=pages[location.hash.slice(1).split('/')[0]]||pages.home
 const ids=pg.role===0?['home','catalog','category','flash','digital','cart','orders','me','messages','assistant','ai']:all.filter(x=>x.role===pg.role&&x.id===x.base).map(x=>x.id)
 modal.className='drawer'
 modal.innerHTML=between(title(roles[pg.role])+'<button onclick="modal.close()">关闭　×</button>')+ids.map(id=>link(icon(navIcon(pages[id].name))+pages[id].name,id)).join('')+link('切换入口','choose')
 modal.showModal()
}
function showIndex(){
 modal.className=window.mmPreviews?'visual':''
 modal.innerHTML=div('toolbar',between(title('My Market　/　第二版')+'<button onclick="modal.close()">关闭　×</button>')+'<input placeholder="搜索页面、角色或英文标识" oninput="indexList(this.value);modal.scrollTop=0">'+row(roles.map((r,i)=>'<button onclick="document.getElementById(\'r'+i+'\')?.scrollIntoView()">'+r+'</button>').join('')))+ '<article></article>'
 indexList();modal.showModal();modal.scrollTop=0
}
document.addEventListener('click',e=>{let a=e.target.closest('a');if(!a)return;if(a.hash==='#menu'){e.preventDefault();showMenu()}else if(a.hash==='#index'){e.preventDefault();showIndex()}else if(modal.open)modal.close()})
onhashchange=render
onkeydown=e=>{if(e.defaultPrevented||document.querySelector("dialog[open]")||e.target.closest("input,textarea,select,[contenteditable]")||e.altKey||e.metaKey||e.ctrlKey)return;if(e.key==='ArrowRight')rail.lastElementChild.click();if(e.key==='ArrowLeft')rail.firstElementChild.click();if(e.key==='/'||e.key==='i'){e.preventDefault();showIndex()}}
render()
if(location.hash==='#index')showIndex()

// Product and model choices reuse the detail layout without duplicating catalog entries.
function variant(id,i,body){
 if(id==='model'&&modelNames[i]&&window.officeModel)return window.officeModel(i)
 if(id==='model'&&modelNames[i]){
  const m=modelNames[i]
  return body.replaceAll('Atlas Pro',m).replaceAll('atlas-pro',m.toLowerCase().replace(' ','-')).replace('ATLAS',m.split(' ')[0].toUpperCase()).replaceAll('128K',[128,64,128,32,64,128][i]+'K').replace('2.00',modelPrices[i][0].toFixed(2)).replace('8.00',modelPrices[i][1].toFixed(2))
 }
 return body
}
