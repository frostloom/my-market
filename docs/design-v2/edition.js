// Edition 02 · storefront
Object.assign(shapes,{
  plus:'M12 4v16M4 12h16', minus:'M4 12h16', down:'M5 9l7 7 7-7', back:'M20 12H4m7-7-7 7 7 7', out:'M4 20 20 4M5 4h15v15', close:'M5 5l14 14M19 5 5 19',
  expand:'M8 3H3v5M16 3h5v5M3 16v5h5M16 21h5v-5', truck:'M2 17V5h13v12H8m-4 0H2m13-9h4l3 5v4h-1m-4 0h-2m-7 0a2 2 0 1 1-4 0 2 2 0 0 1 4 0m13 0a2 2 0 1 1-4 0 2 2 0 0 1 4 0',
  bookmark:'M6 3h12v18l-6-4-6 4z',gift:'M4 10v11h16V10M2 6h20v4H2zM12 6v15M12 6Q2 6 6 2Q9 0 12 6Q22 6 18 2Q15 0 12 6',tune:'M3 7h10m4 0h4M3 17h4m4 0h10M13 5v4m-2 6v4'
})
const edBtn=(doit,content,label,c='')=>'<button type="button" class="edBtn '+c+'" data-ed="'+doit+'" aria-label="'+label+'">'+content+'</button>'
const edRound=(k,cmd,alt)=>edBtn(cmd,icon(k,19),alt,'ed-round')
const edArrow=icon('out',15)

function editionBar(id,wordmark,menu){
 const selected={spec:'product',ratings:'product',credit:'digital',membership:'digital'}[id]||id
 return '<header class="ed-header">'+wordmark+'<nav>'+list('精选:home|全部商品:catalog|家居生活:category|限时购:flash|AI 权益:digital|AI 工作台:ai',x=>{let [n,k]=x.split(':');return link(n+(k==='ai'?icon('out',13):''),k,k===selected?'active':'')})+'</nav>'+
 div('ed-tools',link(icon('search',20)+'<span>搜索</span>','search')+link(icon('heart',20),'saved')+link(icon('user',20),'me')+link(icon('bag',20)+'<sup>2</sup>','cart')+menu)+'</header>'
}
function editionFoot(brand){
 return '<footer class="ed-foot">'+div('ed-fTop',div('',brand+small('日用器物　 /　 数字工作空间'))+list('探索|订单与服务|工作空间',(n,i)=>div('',strong(n)+list(['全部商品:catalog|山序器物:shop|限时购:flash','我的订单:orders|售后服务:returns|AI 客服:assistant','AI 工作台:ai|商家中心:merchant|运营入口:choose'][i],v=>link(...v.split(':'))))))+between(small('© 2026 My Market')+edBtn('top','回到顶部　↑','回到顶部'))+'</footer>'
}
const edGoods=[
 ['N° 28','灯具','蘑菇桌灯','Cherry Dome','LT-028','直径 28 × 高 36 cm','烤漆金属','浅弧灯罩把光收在桌面，侧坐时，灯泡恰好藏在檐口之后。','适合放在宽 40 cm 以上的床头柜或书桌一角。'],
 ['N° 04','音频','静音头戴耳机','Halo','HE-02','耳罩直径 9 cm','铝合金与软质织物','耳罩环抱双耳，沿着头梁滑动到合适的位置。','可折叠收纳，随附充电线与收纳袋。'],
 ['N° 07','杯具','云朵咖啡杯碟','Crema','CU-220','容量 220 ml','高温陶瓷','厚实的圆弧杯身，配一只微微上翘的浅碟。','建议用柔软海绵手洗。杯碟各一件。'],
 ['N° 16','文具','手缝皮革手帐','Folio','NB-A5','14.8 × 21 cm','植鞣牛皮与米色道林纸','一根皮扣拢住纸页，皮面会慢慢留下手指的温度。','可更换 A5 内芯，钢笔为陈列道具。'],
 ['N° 12','桌面','原木色机械键盘','Type 68','KB-068','31 × 10 cm','PBT 键帽','右下角的一点朱红，在一片象牙白里标出常用键。','68 键紧凑布局，随附连接线。'],
 ['N° 23','随身','帆布托特包','Canvas','TB-02','宽 38 × 高 32 cm','水洗帆布与牛皮','包底留有宽度，装下平板、一把折伞和一天的随身物件。','皮质提手避免浸水，帆布局部清洁。'],
 ['N° 03','家具','胡桃木矮凳','Pebble','ST-42','座高 42 cm','北美黑胡桃木','厚实的圆面收了一圈弧边，三只凳腿顺着木纹向外舒展。','木材纹理自然有别。请远离长期日晒。'],
 ['N° 09','音频','便携蓝牙音箱','Tuner','BS-09','18 × 10 × 8 cm','织物与金属','调节音量只要转动顶上的金属旋钮，网罩透出细密的纹理。','蓝牙连接，随附 USB 充电线。'],
 ['N° 32','杯具','琥珀玻璃水具','Amber','GL-01','壶 900 ml / 杯 220 ml','烟棕色玻璃','壶嘴沿着弧线向外收尖，水影透过烟棕色的玻璃。','一壶一杯，适合常温饮水。']
]
const edColors=['樱桃红','燕麦白','苔绿色']
const edTitle=(cn,en,after='')=>'<div class="ed-title"><h2>'+cn+'</h2><em>'+en+'</em>'+after+'</div>'
const edFigure=(name,cls='')=>div('ed-photo '+name+' '+cls,'')
const edFav=new Set([2,7,3])
const edFavorite=i=>edBtn('fav/'+i,icon('heart',18),'收藏'+goods[i],edFav.has(i)?'ed-like yes':'ed-like')
function edLife(i,cls=''){
 const k=(i-1)%4
 return '<div class="ed-photo ed-lifestyle '+(i>4?'ed-inside':'ed-studio')+' '+cls+'" style="background-position:'+k%2*100+'% '+Math.floor(k/2)*100+'%"></div>'
}
const edTarget=i=>i===10?'membership':i===9?'credit':i?'product/'+i:'product'
function edCard(i){
 const g=edGoods[i]
 return '<article class="ed-card">'+edFavorite(i)+link(div('ed-tile',i<9?i===0?edFigure('finish0')+edFigure('night','ed-hover'):pic(i)+edLife(i,'ed-hover'):div('ed-pass jade',i===9?'Credit':'Studio'))+div('ed-cardMeta',small(g?g[3]+'　 /　 '+g[1]:'Workspace')+strong('¥ '+prices[i].toLocaleString('en-US')))+sub(goods[i])+(i===0?div('ed-dots','<i></i><i></i><i></i>'):'') ,edTarget(i))+'</article>'
}
const edGrid=arr=>div('ed-grid',arr.map(edCard).join(''))
const edCollection=()=>div('ed-curate',edTitle('本期选物','The Edit',more('浏览所有商品','catalog'))+edGrid([0,2,7,6]))
const edScene=(i=0)=>{
 const [theme,label,heading1,heading2,chinese,cta,id]=[
  ['night','THE DECEMBER ISSUE','Quiet','Hours','暮色入室<span class="ed-pause">，</span><wbr>灯下慢读','探索蘑菇桌灯','product'],
  ['day','THE DESK COLLECTION','At the','Window','在窗边，安放一日的秩序','浏览书房选物','category'],
  ['jade','THE DIGITAL COLLECTION','Studio','Glass','为创作，留一间数字工作室','探索 AI 权益','digital']
 ][i]
 return '<section class="ed-scene '+theme+'">'+div('ed-cover',div('ed-label','<i></i>'+label+'　 /　 0'+(i+1))+'<h1>'+heading1+' <em>'+heading2+'</em></h1><h2>'+chinese+'</h2>'+link(cta+icon('right',19),id,'ed-cta'))+div('ed-player',edRound('back','scene/'+(i+2)%3,'上一辑')+'<span>0'+(i+1)+'</span><i style="--slide:'+i+'"></i>03'+edRound('right','scene/'+(i+1)%3,'下一辑'))+link(['山序器物　 /　 LT–028','冬日书房　 /　 选物 04','My Market　 /　 Studio'][i]+edArrow,id,'ed-caption')+'</section>'
}
function edSet(id,body){Object.assign(pages[id],{body,mode:'wide',action:''})}
edSet('home',edScene()+edCollection()+div('ed-story',link(edFigure('closeup'),'product')+div('ed-storyText',cap('STUDIO VISIT　　 01')+'<em>Shanxu</em>'+title('山序器物，漆色的深浅')+p('从一小块色样到一整面弧形灯罩，同一种红会有多少变化？走近灯檐，看窗光在漆面上转弯。')+more('走进店铺','shop')+link(edFigure('lived1'),'ratings')))+div('ed-curate',edTitle('随身系列','On the Move',more('全部系列','catalog'))+edGrid([5,1,3,4]))+div('ed-digital',edScene(2)))
const edCategory=['全部','家居生活','数码办公','随身好物','AI 权益']
const edCollections=[[0,2,4,7,6,1,5,3,8,9,10],[0,2,6,8],[1,4,7,3],[5,3,1],[9,10]]
function edCatalog(start=0){
 return '<div class="ed-catalog" data-start="'+start+'">'+between(div('',cap('OBJECT INDEX　/　2026')+edTitle(edCategory[start]==='全部'?'全部商品':edCategory[start],start?'Living':'Catalogue'))+small('My Market　 /　 '+edCategory[start]))+
 '<div class="ed-sort"><nav>'+edCategory.map((x,i)=>edBtn('tab/'+i,x,x,i===start?'selected':'')).join('')+'</nav>'+edBtn('order','价格排序　↕','按价格排序')+edBtn('filters',icon('tune',16)+' 筛选','筛选商品')+'</div>'+
 '<div class="ed-filter" hidden><label>最低价　<input type="number" min="0" placeholder="¥ 0"></label><label>最高价　<input type="number" min="0" placeholder="不限"></label>'+edBtn('clear','重置','重置筛选')+edBtn('apply','查看结果','查看筛选结果','btn')+'</div><div class="ed-list">'+edGrid(edCollections[start])+'</div></div>'
}
edSet('catalog',edCatalog())
edSet('filter',edCatalog().replace('ed-filter" hidden','ed-filter"').replace('placeholder="不限"','placeholder="不限" value="500"'))
edSet('category',div('ed-window day',cap('ROOM　 /　 01')+title('冬日书房')+p('把灯放在窗边，给桌面留一小片空白。')+more('选一盏灯','product'))+edCatalog(1))
edSet('shop',div('ed-shop',div('ed-bio',cap('SHANXU OBJECTS　 /　 HANGZHOU')+title('山序器物')+p('在杭州做灯和日用器物。偏爱不复杂的形状，和能随着日光慢慢变化的材质。')+row(btn('联系店铺','messages')+more('买家实拍','ratings')))+edFigure('closeup')+edFigure('lived1'))+
 div('ed-curate',edTitle('店铺精选','Shanxu',small('杭州发货　 ·　 4.9 分'))+edGrid([0,6,2,8,3,5])))
edSet('search',div('ed-find',cap('FIND AN OBJECT')+'<label>'+icon('search',28)+'<input type="search" value="桌面" placeholder="搜索商品、店铺或品类" aria-label="搜索商品"></label>'+row(['桌灯','杯具','音频','AI','山序器物'].map(x=>edBtn('find/'+x,x,x)).join('')))+div('ed-list',edGrid([0,3,4,7])))
edSet('noHits',pages.search.body.replace('value="桌面"','value="蓝色壁灯"').replace('<div class="ed-list">','<div class="ed-list">'+edTitle('没有匹配商品','')+p('试试上面的关键词，或浏览以下推荐。')))
edSet('digital',edScene(2).replace('href="#digital"','href="#plans"').replace('探索 AI 权益','比较月卡套餐')+
 div('ed-curate',edTitle('选择权益','Workspace',more('进入工作台','ai'))+div('ed-offers',[['Credit','余额充值','按实际调用量扣费，适合不定期使用。','¥ 100','credit','即时发放','不限模型'],['Studio','订阅月卡','固定周期额度，适合每天稳定调用。','¥ 99','membership','30 天','周期额度 ¥300']].map(([n,a,b,c,d,e,f])=>link(cap('MY MARKET　 /　 AI')+'<em>'+n+'</em>'+title(a)+p(b)+hr+between(strong(c)+small(e+'　 /　 '+f)+edArrow),d)).join('')))+note('支付前需要选择有权接收权益的工作空间。充值和月卡的发放进度可在订单详情中查看。'))
edSet('flash',div('ed-sale',div('',cap('DECEMBER　 /　 15')+title('冬夜限时购')+p('每款每人限购一件，提交后请在 15 分钟内完成付款。'))+div('',small('本场剩余时间')+'<em>00 : 26 : 14</em>'))+pages.flash.body.slice(pages.flash.body.indexOf('<div class="tabs">')))
function editionMount(id){
 if(id==='product'){const plate=document.querySelector('.ed-plate');let anchor;plate.ontouchstart=e=>anchor=e.touches[0].clientX;plate.ontouchend=e=>{let dx=e.changedTouches[0].clientX-anchor;if(Math.abs(dx)>60){let els=document.querySelectorAll('.ed-thumbs button');els[(Number(plate.closest('.ed-pdp').dataset.view)+els.length+(dx<0?1:-1))%els.length].click()}}} if(id==='filter')edRefresh(); if(id==='shop'&&location.hash.includes('shop/1'))document.querySelector('.store main').innerHTML=edSecondShop; if(id==='saved')document.querySelector('.store main').innerHTML=edSaved()
}


// Product dossier
const edPhotos=['finish0','night','closeup','day','lived1']
const edNames=['正面','夜间','漆面','日间','窗边']
const edShopLink=i=>[1,4,7].includes(i)?'shop/1':'shop'
const edStore=i=>[1,4,7].includes(i)?'构造实验室':'山序器物'
function edDiagram(){
 return '<svg viewBox="0 0 510 370" class="ed-diagram" aria-label="灯罩直径 28 厘米，灯高 36 厘米，底座直径 12 厘米"><g fill="none" stroke="currentColor" stroke-width="1.05">'+
 '<path d="M110 150C110 110 164 79 222 79C280 79 334 110 334 150Q222 154 110 150ZM111 150Q222 174 333 150M208 153C206 221 200 272 176 321Q222 331 268 321C244 272 238 221 236 153M176 321v5q46 10 92 0v-5M216 79v-4a9 9 0 1 1 12 0v4"/>'+
 '<path stroke-width=".6" d="M110 132V25M334 132V25M110 33h224M173 335v22m98-22v22m-98-7h98M257 59H403M289 330h114M395 59v271"/><path opacity=".35" stroke-dasharray="4 4" d="M222 48v291M98 151h250M174 320q48-10 96 0"/>'+
 '<path d="M106 37l8-8m216 8 8-8m53 34 8-8m-8 279 8-8m-230 322 0 0M169 354l8-8m90 8 8-8"/></g>'+
 '<g font-size="14" text-anchor="middle" font-family="Georgia" fill="currentColor"><text x="222" y="22">Ø 28 cm</text><text x="431" y="194">36 cm</text><text x="222" y="368">Ø 12 cm</text></g></svg>'
}
function edDimensions(i){
 const g=edGoods[i]
 return '<section class="ed-dims" id="dimensions">'+div('ed-blueprint',cap('FIG. 02　 /　 '+g[4])+(i?pic(i):edDiagram()))+div('ed-specs',edTitle('规格与尺寸','Details')+items('产品编号~'+g[4]+'|主要材质~'+g[6]+'|产品尺寸~'+g[5]+'|颜色~'+(i?specs[i].split(' · ')[0]:'樱桃红 / 燕麦白 / 苔绿色')+(i?'':'|光源~E14 暖白光 · 2700 K|开关~线控开关 · 线长 1.8 m|包装~灯体、灯泡、使用说明'))+p(g[8]))+'</section>'
}
const edQuestions=i=>'<section class="ed-qa">'+edTitle('购买前常问','Q & A')+'<div>'+[
 ...(i?[[goods[i]+'的尺寸是多少？',edGoods[i][5]+'。'+edGoods[i][8]]]:[['放在床边，光会直照眼睛吗？','灯檐低于灯泡，正常坐姿下光主要落向桌面。床头柜过高时，躺下可能会看到光源，建议先量一下床面与台面的高度差。'],['有多亮，可以当作主阅读灯吗？','随附 2700 K 暖光灯泡，适合睡前翻几页书。要照亮整张工作台，建议另配一盏工作灯。'],['亮面容易留指纹吗？','深色亮漆上会看见指印。断电并等灯罩冷却后，用柔软的干布沿弧面轻拭。']]),
 ['下单后多久发货，退换要保留什么？','现货通常在 48 小时内从杭州寄出。请保留商品、配件和包装，在订单详情选择相应商品申请售后。']].map(([q,a],j)=>'<details '+(j===0?'open':'')+'><summary>'+q+'<i></i></summary>'+p(a)+'</details>').join('')+more('还有疑问，咨询商家','messages')+'</div></section>'
const edGo=(text,id)=>edBtn('go/'+id,text,text)
const edSaved=()=>edTitle('我的收藏','Favourites',more('继续选购','catalog'))+(edFav.size?edGrid([...edFav]):result('还没有收藏','点击商品旁的心形图标，保存喜欢的物件。',btn('浏览商品','catalog')))
const edPdpShop=i=>div('ed-maker',div('ed-mark',i&&[1,4,7].includes(i)?'构':'序')+div('',sub(edStore(i))+small('杭州　 ·　 店铺评分 4.9'))+row(ghost(icon('chat',16)+' 咨询商家','messages')+more('进店逛逛',edShopLink(i))))
const edStory=()=>'<section id="material" class="ed-material">'+div('ed-quote',cap('01　 /　 FORM & FINISH')+'<h2>灯亮之前，<br>先看见窗。</h2>'+p('白天，漆面映着窗框和枝叶。天色暗下来，灯罩的红也随之深下去，只在檐口留一圈细亮的线。')+'<em>Cherry <i>Dome</i></em>')+edFigure('closeup')+'</section>'+
 '<section class="ed-light night" id="light">'+cap('02　 /　 DAY & NIGHT')+'<h2>入夜，光落在书页上。</h2>'+div('ed-lightSwitch',edBtn('light/day','日间','查看白天')+edBtn('light/night','夜间','查看夜间','selected'))+'</section>'
const edOtherReview=i=>'<section class="ed-others" id="voices">'+edTitle('买家评价','Reviews')+div('ed-quote',cap('★★★★★　　已购 · '+specs[i])+'<h2>“'+['','耳垫很软，戴着眼镜也能听完一张专辑。','杯碟搭在一起很好看，杯口比想象中薄。','平摊写字刚刚好，皮面用了一周开始有光泽。','省出来的位置够我把鼠标往里挪一点。','装下电脑后还放得下一件薄外套。','坐面边缘磨得很圆，放在玄关换鞋刚好。','转动音量钮的手感很扎实。','下午的光穿过壶身，会在桌上印出一道琥珀色。'][i]+'”</h2>'+p('林一　 /　 购入 12 天后评价'))+'</section>'
function editionDetail(i){
 if(!Number.isInteger(i)||i<0||i>8)i=0
 const [no,category,name,en,code,size,material,desc]=edGoods[i]
 const crumbs=div('ed-path',link('首页','home')+'<i>/</i>'+link('全部商品','catalog')+'<i>/</i>'+link(category,'category')+'<i>/</i>'+name)
 const gallery='<div class="ed-gallery">'+div('ed-thumbs',i?[pic(i),edLife(i),edLife(i,'ed-crop')].map((v,j)=>edBtn('slide/'+j,v,['主图','使用场景','局部细节'][j],j?'':'selected')).join(''):edPhotos.map((v,j)=>edBtn('slide/'+j,edFigure(v),edNames[j],j?'':'selected')).join(''))+
 '<div class="ed-plate">'+(i?pic(i,'ed-mainPic'):edFigure('finish0','ed-mainPic'))+edRound('expand','zoom','放大商品图')+div('ed-plateNum',i?'01　/　03':'01　/　05')+'</div></div>'
 const rating=i?edGo('5.0　·　1 条评价','voices'):link('<span>★★★★★</span>　4.9　 <u>86 条评价</u>','ratings','ed-rate')
 const choices=i?between('规格'+strong(specs[i])):div('ed-shade',between('颜色'+strong(edColors[0]))+div('ed-swatches',edColors.map((x,k)=>edBtn('shade/'+k,'<i></i>',x,k?'':'selected')).join('')))
 const controls=div('ed-buy',between(more(edStore(i),edShopLink(i))+edFavorite(i))+'<h1>'+name+'</h1>'+div('ed-model','<em>'+en+'</em><span>'+code+'</span>')+
 between(div('ed-price','<span>¥</span> '+prices[i].toLocaleString('en-US'))+rating)+
 (prices[i]>=300?link(icon('gift',17)+' 满 300 减 30　<span>领取优惠券　↗</span>','coupons','ed-offer'):p(desc))+
 choices+between('尺寸'+strong(size)+edGo('尺寸指南　↘','dimensions'))+
 between('数量'+div('ed-quantity',edBtn('qty/-1',icon('minus',14),'减少一件')+'<b>1</b>'+edBtn('qty/1',icon('plus',14),'增加一件'))+small('现货 · 杭州发货'))+
 div('ed-actions',ghost(icon('bag',17)+' 加入购物车','cart/'+i)+btn('立即购买　'+icon('right',17),'checkout/'+i))+
 div('ed-assurance',icon('truck',18)+' 48 小时内发货　'+icon('shield',17)+' 支持 7 天退换')+
 '<details class="ed-svc"><summary>配送与售后<i></i></summary>'+p('普通地区包邮。未使用且包装、配件完整的商品可在收货后 7 天内申请退换。')+more('联系店铺','messages')+'</details>')
 return '<div class="ed-pdp" data-sku="'+i+'" data-num="1" data-tone="0" data-view="0">'+crumbs+div('ed-lead',gallery+controls)+
 '<nav class="ed-subnav">'+edGo('商品介绍','material')+edGo('规格与尺寸','dimensions')+edGo('买家评价'+(i?'':' (86)'),'voices')+edGo('常见问题','questions')+'</nav>'+
 (i?'<section id="material" class="ed-altStory">'+edLife(i)+div('ed-quote',cap(no+'　 /　 '+en)+title(desc)+p(material+'　 ·　 '+size))+'</section>':edStory())+
 edDimensions(i)+edPdpShop(i)+(i?edOtherReview(i):'<div id="voices">'+(window.reviewExcerpt?.()||'')+'</div>')+
 '<div id="questions">'+edQuestions(i)+'</div>'+div('ed-curate',edTitle('一起搭配','In Good Company',more('全部商品','catalog'))+edGrid([2,6,7,3,0].filter(v=>v!==i).slice(0,4)))+'</div>'
}
edSet('spec',div('ed-path',more('返回蘑菇桌灯','product'))+edDimensions(0)+edQuestions(0))
function edRefresh(){
 const el=document.querySelector('.ed-catalog'); if(!el)return
 const values=[...el.querySelectorAll('input')].map(x=>Number(x.value))
 const arr=edCollections[Number(el.dataset.start)].filter(k=>prices[k]>=values[0]&&(!values[1]||prices[k]<=values[1]))
 if(el.dataset.sort)arr.sort((a,b)=>(prices[a]-prices[b])*Number(el.dataset.sort))
 el.querySelector('.ed-list').innerHTML=arr.length?edGrid(arr):result('没有符合条件的商品','可试着放宽价格范围。',edBtn('clear','清空筛选','清空筛选','btn'),'',false)
}
function edFind(){
 const input=document.querySelector('.ed-find input'),v=input.value.trim().toLowerCase()
 const arr=goods.map((_,i)=>i).filter(i=>[goods[i],specs[i],edStore(i),...(edGoods[i]||[]),...([0,3,4,7].includes(i)?['桌面']:[])].join(' ').toLowerCase().includes(v))
 document.querySelector('.ed-list').innerHTML=arr.length?edGrid(arr):edTitle('没有匹配商品','')+p('试试上面的关键词，或浏览以下推荐。')+edGrid([0,3,4,7])
}
document.addEventListener('input',e=>{if(e.target.closest('.ed-find'))edFind()})
document.addEventListener('click',e=>{
 const b=e.target.closest('[data-ed]'); if(!b)return
 const [cmd,arg]=b.dataset.ed.split('/'),n=Number(arg),d=document.querySelector('.ed-pdp'),cat=document.querySelector('.ed-catalog')
 if(cmd==='top')scrollTo({top:0,behavior:'smooth'})
 if(cmd==='scene')b.closest('.ed-scene').outerHTML=edScene(n)
 if(cmd==='go')document.getElementById(arg)?.scrollIntoView({behavior:'smooth'})
 if(cmd==='find'){document.querySelector('.ed-find input').value=arg;edFind()}
 if(cmd==='fav'){if(edFav.has(n))edFav.delete(n);else edFav.add(n);document.querySelectorAll('[data-ed="fav/'+n+'"]').forEach(el=>{el.classList.toggle('yes',edFav.has(n));el.setAttribute('aria-pressed',edFav.has(n))});if(screenEl.dataset.id==='saved')document.querySelector('.store main').innerHTML=edSaved()}
 if(cat){
  if(cmd==='tab'){cat.dataset.start=n;cat.querySelectorAll('nav button').forEach((x,j)=>x.classList.toggle('selected',j===n));edRefresh()}
  if(cmd==='order'){cat.dataset.sort=cat.dataset.sort==1?-1:1;b.textContent=cat.dataset.sort==1?'价格从低到高 ↑':'价格从高到低 ↓';edRefresh()}
  if(cmd==='filters'){const box=cat.querySelector('.ed-filter');box.hidden=!box.hidden}
  if(cmd==='clear'){cat.querySelectorAll('input').forEach(x=>x.value='');edRefresh()}
  if(cmd==='apply')edRefresh()
 }
 if(!d)return
 const $=k=>d.querySelector(k),dp=d.dataset
 if(cmd==='light'){
  const light=$('.ed-light');light.classList.toggle('day',arg==='day');light.classList.toggle('night',arg==='night')
  light.querySelector('h2').textContent=arg==='day'?'午后，窗影落在漆上。':'入夜，光落在书页上。'
  light.querySelectorAll('button').forEach(x=>x.classList.toggle('selected',b===x))
 }
 if(cmd==='shade'){
  dp.tone=n;$('.ed-shade b').textContent=edColors[n]
  d.querySelectorAll('.ed-swatches button').forEach((x,j)=>x.classList.toggle('selected',j===n))
  $('.ed-thumbs button').innerHTML=edFigure('finish'+n)
 }
 if(cmd==='shade'||cmd==='slide'){
  dp.view=cmd==='shade'?0:n
  const j=Number(dp.view)
  $('.ed-mainPic').outerHTML=Number(dp.sku)?(j?edLife(+dp.sku,'ed-mainPic'+(j===2?' ed-crop':'')):pic(+dp.sku,'ed-mainPic')):edFigure(j?edPhotos[j]:'finish'+dp.tone,'ed-mainPic')
  $('.ed-plateNum').textContent='0'+(j+1)+(Number(dp.sku)?'　/　03':'　/　05')
  d.querySelectorAll('.ed-thumbs button').forEach((x,k)=>x.classList.toggle('selected',k===j))
 }
 if(cmd==='qty'){dp.num=Math.min(36,Math.max(1,Number(dp.num)+n));$('.ed-quantity b').textContent=dp.num}
 if(cmd==='qty'||cmd==='shade')d.querySelectorAll('.ed-actions a').forEach((x,k)=>x.href='#'+(k?'checkout':'cart')+'/'+dp.sku+'/'+dp.num+'/'+dp.tone)
 if(cmd==='zoom'){
  const dlg=document.createElement('dialog');dlg.className='ed-zoom'
  const slides=[...d.querySelectorAll('.ed-thumbs button')]
  const fill=()=>{dlg.innerHTML=$('.ed-mainPic').outerHTML+edRound('close','dismiss','关闭')+div('ed-zoomNav',edRound('back','prev','上一张')+$('.ed-plateNum').textContent+edRound('right','next','下一张'))}
  const move=step=>{slides[(+dp.view+slides.length+step)%slides.length].click();fill()}
  fill();document.body.appendChild(dlg);dlg.showModal()
  dlg.onclick=ev=>{let action=ev.target.closest('[data-ed]')?.dataset.ed;if(action==='prev'||action==='next')move(action==='next'?1:-1);else dlg.close()}
  dlg.onkeydown=ev=>{if(ev.key==='ArrowLeft'||ev.key==='ArrowRight')move(ev.key==='ArrowRight'?1:-1)}
  dlg.onclose=()=>dlg.remove()
 }
})

const edSecondShop=div('ed-shop',div('ed-bio',cap('STRUCTURE LAB　 /　 HANGZHOU')+title('构造实验室')+p('一张桌面，两种声音。收集兼顾触感和听感的数码器物。')+row(btn('联系店铺','messages')+more('探索音箱','product/7')))+edLife(7)+edLife(1))+div('ed-curate',edTitle('店铺精选','Structure Lab')+edGrid([1,4,7]))
for(let card of [false,true]){
 const variant=card?10:9
 const notes=card?
  [['可用额度','每 5 小时 ¥20，每周 ¥90，30 天内合计 ¥300。多个窗口同时生效。'],['适用范围','优先抵扣套餐内模型的费用。套餐外的模型使用账户余额。'],['订阅管理','在工作台查看当前窗口、续费状态和下次恢复时间。']]:
  [['到账方式','支付成功后，充值余额将直接记入下方选中的工作空间。'],['计费规则','按模型实际输入与输出用量扣费，可在调用明细核对。'],['订单与退款','在订单与流水中查看发放结果，符合条件的订单可发起退款。']]
 edSet(card?'membership':'credit','<div class="ed-rights">'+div('ed-path',link('商城','home')+'　/　'+link('AI 权益','digital')+'　/　'+goods[variant])+
 div('ed-grant',div('ed-plastic jade',cap('MY MARKET　 /　 WORKSPACE')+'<em>'+(card?'Studio':'Credit')+'</em>'+small(card?'30 DAYS　　/　　AI–030':'ON DEMAND　　/　　AI–100'))+
 div('ed-grantCopy',cap(card?'SUBSCRIPTION　 /　 30 天':'CREDIT　 /　 按量使用')+'<h1>'+goods[variant]+'</h1>'+p(card?'为每天的研究与创作配置固定额度。':'按实际用量付费，适合灵活安排的项目。')+
 between(div('ed-price','¥ '+prices[variant])+more(card?'比较套餐':'模型单价',card?'plans':'models'))+hr+
 (card?between('周期额度'+strong('¥ 300　 /　 30 天')):between('充值后余额'+strong('¥ 286.40　→　¥ 386.40')))+hr+
 between('受益工作空间'+more('管理授权','workspace'))+
 div('ed-to',icon('layers',23)+div('',strong('青屿工作室')+small('WS-024　 /　 已授权'))+icon('check',18))+
 div('ed-actions',ghost('加入购物车','cart/'+variant)+btn('确认选购　'+icon('right',17),'checkout/'+variant))+
 p('提交订单前可在结算页更换工作空间。')))+
 div('ed-terms',notes.map(([x,y],j)=>div('',cap('0'+(j+1))+sub(x)+p(y))).join(''))+
 row(more('查看发放记录','ledger')+more('咨询 AI 客服','assistant'))+'</div>')
}
