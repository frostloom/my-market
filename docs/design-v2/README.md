# My Market 第二版 · Quiet Hours

用浏览器打开 [index.html](index.html)。不需要安装依赖、登录或启动服务。点击底部「全站设计」或按 I 键查找页面，左右方向键翻页，Esc 关闭目录。底部浮条只用于审稿。手机端顶栏菜单展示当前角色的业务导航。

共 170 个独立画面，含业务页、详情、确认、空态与失败状态。同一商品模板切换 SKU 不重复计数。完整列表见 [逐页索引](pages.md)。

| 角色 | 画面数 | 建议先看 |
| --- | ---: | --- |
| 商城 | 61 | [首页](index.html#home) · [栏目](index.html#category) · [桌灯](index.html#product) · [混合结算](index.html#checkout) · [AI 客服确认](index.html#confirmAI) |
| 商家中心 | 23 | [经营](index.html#merchant) · [上架](index.html#edit) · [发货](index.html#ship) · [售后](index.html#decision) |
| 平台运营 | 26 | [分析](index.html#analytics) · [商家审核](index.html#applications) · [秒杀](index.html#campaigns) · [履约](index.html#fulfill) |
| AI 工作台 | 26 | [空间](index.html#ai) · [模型](index.html#models) · [对话](index.html#console) · [接入](index.html#access) |
| AI 管理 | 26 | [网关](index.html#overview) · [渠道](index.html#channels) · [计费](index.html#bills) · [审计](index.html#audit) |
| 公共页面 | 8 | [登录](index.html#signin) · [身份入口](index.html#choose) · [表单与反馈](index.html#feedbackStates) |

## 第二版体验路线

1. [蘑菇桌灯](index.html#product) 支持五种视角、三色切换、灯光日夜对照、尺寸图、问答及关联评价。选燕麦白两件，放入购物车后可切换优惠券，核对金额。另可直接查看 [咖啡杯碟](index.html#product/2)、[机械键盘](index.html#product/4) 和 [帆布托特包](index.html#product/5) 等商品的场景图。
2. [评价](index.html#ratings) 可切换带图、尺寸和中差评，打开照片浏览。总评分按 86 条模拟记录汇总，列表仅展开 6 条精选样例。[撰写评价](index.html#write) 能调整星级、选择标签和预览本地照片。到 [商家回复](index.html#feedback) 或 [审核队列](index.html#moderation) 查看处置界面。演示状态仅保留在当前页面会话。
3. [购物车](index.html#cart) 默认展示实物与 AI 余额混合下单，可选购、改色、更换收件信息与工作空间，经模拟支付查看回执。单独浏览 [余额充值](index.html#credit) 或 [订阅权益](index.html#membership) 可查看发放与使用说明。
4. [商家中心](index.html#merchant) 切换交易趋势，进入 [编辑商品](index.html#edit) 调整字段并预览。[平台分析](index.html#analytics) 按经营口径看数据。[AI 工作台](index.html#ai) 查看小时热力图、筛选模型。[网关总览](index.html#overview) 查看调用与线路情况。

源文件入口按顺序载入页面清单、领域布局和查看器。基础清单与第一版保持编号一致。edition 负责商城和通用视觉，trade 负责交易与账号，reviews 负责多角色评价，work 负责工作台，auth 负责公共状态。全站目录使用 assets/gallery.js 内的 170 张页面缩略图，支持离线检索和跳转。

## 范围与依据

基线为 main 分支 2281bf55。该版本没有浏览器前端。用删除提交 cb710efa 的父版本核对五套历史界面，共 40 个业务页或视图。下表逐一列出。另参考 [项目说明](../../README.md)、[架构设计第 12 节](../superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md)、Commerce Edge 与 Trade 的控制器、[14 个指标定义](../../analytics/semantics/metrics/v1.yaml)。角色用于分组。按架构设计，商城和 AI 工作台可以共用顾客应用，商家、平台和 AI 管理可以共用运营应用。

所有数字、品牌样品、人物、评价、模型、商品参数、示例地址和订单状态均为虚构，各画面可独立展示不同时间点。样稿支持部分表单输入、筛选、图表切换和购买流程，部分次要控件仅展示外观。登录、支付、对话、密钥和发货均未接后端，不会保存信息。搜索、收藏、栏目编排、经营概览、物流轨迹、活动创建等是设计提案。历史页面覆盖只代表视觉范围，具体接口、可用状态与角色权限需在实现时对照服务版本。

## 视觉与交互

- 商城采用暖瓷白 #FAF8F3、酒红 #752E29 和墨褐 #241F1B，主视觉用樱桃红桌灯和斜射自然光。商品图以主图、日常场景和细节分层呈现。AI 工作台以松绿 #194C42、浅青灰和细线图案区分数字权益。
- 商城标题用宋体，正文、表单与运营数据用系统无衬线字体。桌面正文 14 px，次要信息 13 px，首页使用大号斜体西文配合宋体小标题，交易数据使用等宽数字。后台采用暖灰与青灰底色，状态同时标明文字和颜色。
- 大屏用 225 px 侧栏，详情采用主内容与摘要双栏。手机改为抽屉导航、双列商品和单列订单，表格按字段名重排。宽表操作跟随每条记录。
- 混合订单按店铺拆分，实体地址和 AI 受益空间分开验证。退款明确展示订单项、实付、处理中占额和可退上限。权益结果未知时先核对，防止重复发放。
- 客服涉及写操作时先给出预览，再由用户确认。失效时提示重新预览。模型对话与客服会话分开，调试入口注明消耗租户额度。
- 九份生成图像位于 assets，包括三色灯具、漆面特写、六幅示例晒单和九件商品的陈列及场景图。图集通过 CSS 定位取景。图标、图表和文字由本地页面渲染，无外部字体或资源请求。

## 历史界面对应表

历史文件名省略 .vue。顾客、商家、运营目录分别位于 apps 下的 customer-web、merchant-web、operations-web。AI 用户和管理视图分别位于 services/gateway/web/src 下的 portal/views、dashboard/views。

| 旧应用 | 文件 | 对应画面 |
| --- | --- | --- |
| 顾客 | CatalogPage | [商品目录](index.html#catalog) · [详情](index.html#product) · [购物车](index.html#cart) |
| 顾客 | CheckoutFlow | [确认订单](index.html#checkout) · [收银台](index.html#payment) · [支付完成](index.html#paid) |
| 顾客 | OrdersPage | [订单](index.html#orders) · [收货](index.html#receive) · [售后](index.html#returns) |
| 顾客 | WelfarePage | [领券](index.html#coupons) · [我的券](index.html#claimed) |
| 顾客 | ReviewsPage | [我的评价](index.html#reviews) · [发表](index.html#write) |
| 顾客 | MessagingPage | [店铺会话](index.html#messages) · [举报](index.html#report) |
| 商家 | OnboardingPage | [入驻](index.html#join) · [退回](index.html#rejected) |
| 商家 | ShopsPage | [店铺切换](index.html#shops) |
| 商家 | MembersPage | [成员管理](index.html#members) |
| 商家 | ProductsPage | [商品](index.html#products) · [送审](index.html#preview) |
| 商家 | ShopOrdersPage | [订单](index.html#shopOrders) · [发货](index.html#ship) |
| 商家 | ShopReviewsPage | [评价](index.html#feedback) · [回复](index.html#reply) |
| 运营 | AnalyticsPage | [经营分析](index.html#analytics) · [指标查询](index.html#metrics) |
| 运营 | MerchantConsole | [申请](index.html#onBehalf) · [代建商品](index.html#opsShop) · [审核](index.html#moderateProducts) |
| 运营 | SeckillCampaigns | [秒杀](index.html#campaigns) · [预约](index.html#reservations) · [异常](index.html#poison) |
| 运营 | ReportQueue | [举报](index.html#govern) · [时间线](index.html#caseFile) |
| 运营 | ModerationQueue | [评价审核](index.html#moderation) |
| 运营 | DisputeQueue | [售后仲裁](index.html#disputes) · [退款](index.html#payback) |
| 运营 | FulfillmentQueue | [履约](index.html#fulfill) · [重试](index.html#retry) |
| AI 用户 | HomeView | [空间概览](index.html#ai) |
| AI 用户 | CatalogView | [模型目录](index.html#models) |
| AI 用户 | ConsoleView | [对话工作台](index.html#console) |
| AI 用户 | AccessView | [接入](index.html#access) · [密钥](index.html#keys) |
| AI 用户 | WalletView | [余额与兑换](index.html#wallet) · [充值](index.html#recharge) |
| AI 用户 | PlansView | [月卡](index.html#plans) · [取消续费](index.html#renew) |
| AI 用户 | ConsumptionView | [用量](index.html#usage) · [调用记录](index.html#requests) |
| AI 用户 | OrdersView | [流水](index.html#ledger) · [退款确认](index.html#walletRefund) |
| AI 管理 | OverviewView | [网关](index.html#overview) |
| AI 管理 | SalesView | [销售统计](index.html#sales) |
| AI 管理 | BillsView | [账单](index.html#bills) |
| AI 管理 | VouchersView | [兑换码](index.html#vouchers) |
| AI 管理 | PlanManageView | [月卡配置](index.html#planManage) |
| AI 管理 | SubscriptionView | [订阅入账](index.html#subscription) |
| AI 管理 | ModelsView | [定价](index.html#pricing) |
| AI 管理 | ChannelsView | [渠道](index.html#channels) · [导入](index.html#importModels) |
| AI 管理 | ProvidersView | [熔断观测](index.html#providers) |
| AI 管理 | ReconcileView | [对账](index.html#reconcile) |
| AI 管理 | AuditView | [客服审计](index.html#audit) |
| AI 管理 | CustomerServiceView | [客服配置](index.html#cs) |
| AI 管理 | TryView | [调试](index.html#try) · [原始响应](index.html#raw) |

原共用 AuthGate、ChatDock、RechargeModal、ProviderModelImport 分别见 [登录](index.html#signin)、[商城助手](index.html#assistant) 与 [运营助手](index.html#agent)、[充值](index.html#recharge)、[模型导入](index.html#importModels)。
