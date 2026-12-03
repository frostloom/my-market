# 平台、店铺、买家与 AI Workspace 授权矩阵

> 状态：目标授权验收规格；pre-R4 文档准备，不是已部署实现
>
> 权威：[已批准总体设计](../superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md) §6、§7、§9、§11。

## Global Constraints

- 仅文档与离线验收；不修改产品代码、Proto、Schema、Compose、CI、R4 worktree，不提交。
- Keycloak 负责标准 OIDC 身份与基础平台角色；业务数据库负责动态成员、所有权和对象资格。Edge 本地 JWT 验签/路由校验后仍须由领域服务授权；Edge 不写业务数据库。
- 矩阵列出首版能力和拒绝边界，不承诺已上线接口/物理表。领域查询不跨 Schema Join/写入；跨界查询用受认证服务 API 或可验证事实。

```normative
subject: request-body-identity
polarity: forbid
claim: 请求体身份字段永不可信，不能作为授权身份来源。
```

## Identity boundary

请求体身份字段永不可信。`subject_id`、`buyer_subject_id`、`workspace_id`、`merchant_id`、`shop_id` 都不能作为身份来源；URL/查询参数、Header 和 LLM 意图中的 ID 同样只是候选定位，不构成授权。

- `subject_id` 从验证 issuer、Audience、有效期、签名后的 Keycloak `sub` 取得；Keycloak 基础角色与 ShopMember/对象权限分离。不能因为 JWT 有 Shop 相关粗粒度入口角色就默认拥有某个 Shop。
- Trade 读取 Checkout/MerchantOrder 的 `buyer_subject_id` 或 `shop_id`，Core 重查 Shop → Merchant 与有效 ShopMember；返回的权威范围覆盖/核验请求候选范围，冲突拒绝而不是随请求切换身份。
- Billing 从已验证 API Key、JWT 的有效 Workspace Member 查询或受验证服务上下文推导 `workspace_id`；API Key 与 Billing Account/Member 的授权、撤销、scope 都应检查，不能让调用者随 body 选择别人的余额。
- 内部服务验证服务 Principal、Audience、RPC 权限和短期用户代理上下文（主体/对象/期限）；Service Account 只授予明确系统操作，不默认读全店订单/任意 Workspace。JWKS 缓存本地验签，Keycloak 不进入逐请求同步热路径。
- 拒绝优先、最小权限：缺失/撤销成员、对象不匹配、权限源不可查询、命令版本不明或代理过期均失败关闭。缓存若无法证明撤销新鲜度，不得用于敏感写授权。平台例外须明确角色、用途、对象、理由和审计，不隐含无限 impersonation。
- 普通买家不需 Workspace。ShopMember 不等于 Workspace Member；旧 `tenant_id` 仅对应 AI `workspace_id`，不是万能商城所有者。

## Authorization matrix

Role 的 Shop 和 AI Workspace 前缀明确角色作用域；Owner、Admin 不会自动获得别的对象权限。Guard/deny 为该操作必须再次检查的边界，Audit 记录权威主体/服务、对象、命令 ID、结果、理由及 Trace ID，不记录 Token/Key 原文。

| Role | Operation | Object scope | Authoritative query source | Guard/deny | Audit |
|---|---|---|---|---|---|
| Customer | 查询公开商品/活动；维护购物车、领券 | 公共可见商品/活动；本人的 Cart/用户券 | Core Catalog/Marketing 的发布/资格；Trade Cart 的 `subject_id`；Core 用户券归属 | 公开读仅发布对象；写用验证主体，领券限额和到期，禁止 body 买家替换 | 加购/领券命令与资格结果 |
| Customer | 确认 Checkout、付款、查询订单/物流 | `checkout_id`、`merchant_order_id` 下本人 `buyer_subject_id` | Trade Checkout/Order/Payment/Fulfillment 权威归属、报价/截止与状态；商品价经 Core API | 重查报价/库存/券、数量、付款期限；不能读别的买家或改已付价格 | Checkout 版本、支付尝试及条件结果 |
| Customer | 申请/撤销售后；提交评论 | 已购订单行及数量、本人 `refund_id`/评论 | Trade Order/AfterSale 归属、剩余预算和期限；Review 调 Trade 查已购资格及本地评论唯一性 | 仅申请不审批；取消仅未执行；无已购资格拒绝评论；AI 写须确认 | 申请行/数量、资格快照与评论版本 |
| Customer | 发起私聊、发送/屏蔽/关闭会话 | 当前本人参与的会话、公开可联系 Shop | Messaging 参与者、屏蔽/治理/留存状态；Core Shop 联系资格 | 不信 body 参与者；附件独立授权；CLOSED/PURGED 禁止发送 | 消息幂等键、参与者判定与留存审计 |
| Shop Owner | 管理店铺、成员、商品和经营订单视图 | 当前有效 Owner 的 `shop_id` | Core ShopMember Owner、Shop → `merchant_id`；Trade 订单 Shop 归属 | 不跨店；成员提升/撤销记录审计；不得代替平台审核自己商品/商家 | 成员前后角色、Shop 对象与理由 |
| Shop Admin | 管理店铺成员/商品；处理本店订单及客服 | 当前有效 Admin 的 Shop | Core ShopMember Admin、Shop/Merchant 关系；Trade Order Shop 归属 | 不夺取 Owner 身份/越权提权；不可改已付价格或读取他店 | 动态成员权限结果和对象版本 |
| Shop Product Manager | 编辑 SKU、发布草稿、提交商品审核/定价 | 当前成员 Shop 的 Catalog/Pricing 对象 | Core ShopMember Product Manager、Catalog Shop 归属与价格版本 | 不能审批自己的发布、处理退款/平台审核；价格变更不改订单快照 | 商品/价格版本与提交审核意图 |
| Shop Order Operator | 查询本店订单、发货/物流登记 | Trade 订单和 physical 履约组的 Shop | Trade Order/Fulfillment 的 `shop_id`/支付状态；Core API 查有效 ShopMember Order Operator | 只可在已付合法状态发货；不得更改金额、审批退款或给 AI 余额 | `merchant_order_id`/`fulfillment_group_id`、发货键与结果 |
| Shop Customer Service | 查询本店售后、批准/拒绝合法退款申请、退货验收 | 本店订单/`refund_id` 的售后对象 | Trade AfterSale/Order 的 Shop 归属、数量/金额/期限；Core 有效 ShopMember Customer Service | 人工审批按冻结规则；不得直接写渠道/Billing、任意改价或超预算退款 | 规则/资格、审批理由、退款阶段与 Trace |
| Shop Customer Service | 商家回复评论、处理私聊 | Review 对象 Shop 和有权处理的当前会话 | Review 评论 Shop 与发布状态；Messaging 当前授权参与者；Core ShopMember Customer Service | 不能改买家评分/内容或读别店私聊；附件单独授权 | 回复版本、会话参与者与消息去重 |
| Platform Operator | 审核商家/商品、营销配置、评论/举报治理 | 指定平台治理对象与职责范围 | Keycloak 已验基础平台角色；Core Merchant/Catalog/Marketing/Review 当前对象/审核状态 | 不能默认冒充买家、随意改账本；作废已锁券先协调 Trade | 平台 Principal、对象、证据、理由和版本 |
| Platform Operator | 异常订单/售后核查与授权范围内人工恢复 | 显式指定 Trade 异常任务/退款；非所有客户隐私 | Keycloak 基础角色；Trade 权威状态、原意图/预算与恢复记录 | 只原意图重排；终态不复活、不换退款键、未知结果先对账；异常审批需理由 | 原键、恢复 generation、证据和结果 |
| Platform Admin | 管理平台基础角色/系统配置、例外治理授权 | 经明确授权的平台管理对象 | Keycloak 角色管理权；Core/Trade/Messaging 各自对象权威查询 | 管理权限不是业务数据库直写权；敏感读取限用途，禁止通用 tenant owner | 角色变更、例外用途、对象与全量管理审计 |
| AI Workspace Owner | 管理 Member/API Key；查询余额/套餐/账单；发起 AI 购买 | 有效 Owner Member 所在 `workspace_id` | Billing Workspace Member Owner、Billing Account 与 API Key 状态/scope；Trade 本人 Checkout | 不得以 Shop Owner 等同 Workspace Owner；不能直接写账本或跨 Workspace | Workspace/主体、Key 指纹、成员/购买命令 |
| AI Workspace Developer | 授权创建/撤销或使用 API Key、调用 AI、查询获准调用记录 | 有效 Developer Member/已验证 Key 所绑定 Workspace | Billing Member Developer、API Key 状态/scope；Gateway 验 Key 后 Billing 额度/预扣权威 | 无成员管理或账单财务写权限；不能 body 选择计费 Workspace | Key 指纹、获准 Workspace、调用与预扣关联 |
| AI Workspace Billing Viewer | 只读余额、套餐与账单 | 有效 Billing Viewer Member 的 Workspace | Billing Member Billing Viewer、Billing Account 与账单归属 | 不签发 Key、不调用 AI、不扣款/充值、不管理 Member | 只读对象范围、用途与查询审计 |

业务服务实现还需为每条命令细化最小 capability，不把表中角色组合硬编码为全权限。所有 Role 对 body 身份冲突均拒绝；上级角色只在同对象合法范围继承能力，平台角色的例外操作另审计。

## Agent confirmation

Agent 不直接读写商城表。只读工具（商品搜索/比较、订单/支付/售后、券和活动、商家处理进度）仍通过受认证 API 按相同对象权限查询；模型生成的 user/merchant ID 不能扩大只读范围。

写工具限购物车变更、领券、创建私聊草稿、创建退款/退货申请：

1. LLM 只产生结构化意图，商城服务从认证上下文取得主体，不信模型提供的用户/商家 ID。
2. 服务重查价格、库存、权限、状态和版本，返回规范化预览及命令哈希；预览不是已执行业务。
3. 用户明确确认；一次性令牌绑定主体、对象、命令哈希、版本和期限，服务端验证完整绑定，过期/版本变化/对象替换必须重新预览确认。
4. Java 命令处理器用幂等键执行，令牌消费与本地命令/去重结果同事务；同键重放只返原结果，同令牌新意图拒绝。
5. 业务审计关联 Langfuse Trace ID，但业务审计与 LLM 可观测各自持有职责；日志不记录原 Token/Key/无必要隐私内容。

AI 无权直接批准退款、改价或商家审批。服务身份不能规避用户确认；权限源不可用、用户撤销/ShopMember 移除、余额受益 Workspace 不符、Prompt Injection 替换对象均拒绝。跨域执行失败按[状态机](state-machines.md)原意图恢复，不能让 Agent 编造退款/支付成功。

## Review Focus

- 必需验收：`test_authorization_ignores_body_identity_fields`、`make verify-platform-plans`；结构门禁不证明运行时防越权。
- 后续负向测试：body/URL/Header/LLM 伪造主体、ShopMember 过期、不同店铺订单、跨 Workspace Key、无已购评论、非参与者私聊、平台越用途读取、确认令牌重放/篡改/版本变化。
- 对照[身份](identity-workspace-model.md)和[聚合](commerce-aggregate-model.md)，不得将 Merchant/Shop/AI Workspace 混为租户，首版不授权不存在的佣金、应收、结算周期、提现或真实分账能力。
