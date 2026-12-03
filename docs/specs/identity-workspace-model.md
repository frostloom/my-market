# Identity 与 AI Workspace 目标模型

> 状态：目标领域规格；pre-R4 文档准备，不是已部署实现
>
> 权威：[已批准总体设计](../superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md) §6、§7、§9、§11。

## Global Constraints

- 只定义领域含义和验收边界；不修改产品代码、Proto、Schema、Compose、CI 或 R4 worktree，不提交。
- 单一写权威；领域数据库不跨 Schema 写入或 Join。迁移后的物理字段、Proto 字段号及消息运输绑定在 R4 合并冻结后单独处理，不能把本规格当成冻结证据。
- 本文的 ID 是稳定、不可复用的领域标识，不是表定义；请求内 ID 只是候选定位条件，不是授权凭证。

```normative
subject: tenant-ownership
polarity: forbid
claim: 禁止通用 tenant 所有者；旧 `tenant_id` 仅映射 AI `workspace_id`。

subject: request-body-identity
polarity: forbid
claim: 请求体身份字段永不可信，不能作为身份来源。
```

## Identity authority

Keycloak 仅提供标准 OIDC/OAuth2 身份能力：注册、登录、密码、MFA、Access/Refresh Token、Session、登出、JWKS 和 Service Account；不自研认证协议，也不设计密码协议。`subject_id` 对应已验证 JWT 的 `sub`；发行者和 Audience 必须验证，不能把不同发行者下同名 `sub` 混用。

Keycloak 保存基础平台角色，不保存动态店铺成员和对象权限。Commerce Core 的 ShopMember、Trade 的订单归属、Review 的已购资格、Messaging 的参与者、Billing 的 Workspace 成员关系才是领域授权权威。

Go Gateway 和 Java Resource Server 使用 JWKS 缓存本地验签，不逐请求同步查询 Keycloak。服务 Principal 与用户主体分离；跨服务请求验证调用者、Audience、代理上下文、期限与 RPC 权限，服务发现不等于服务鉴权。

## Business entities

| Entity | Relationship | Write authority | Invariant |
|---|---|---|---|
| Keycloak subject | 自然人或服务主体；对应 `subject_id` | Keycloak | 人类密码与商城 Session 不长期归 Billing 所有 |
| CustomerProfile | 一个已验证 `subject_id` 的商城资料 | Commerce Core / account-profile | 业务资料不构成新登录身份 |
| Merchant | `merchant_id` 标识经营主体 | Commerce Core / merchant | 不等于买家、Shop 或 AI Workspace |
| Shop | `shop_id` 隶属于一个 `merchant_id` | Commerce Core / merchant | 店铺商品归属与成员权限重查权威关系 |
| ShopMember | `subject_id` 与 `shop_id` 的动态成员和角色关系 | Commerce Core / merchant | 同一人可加入多个店铺；移除成员后不能仅凭旧 JWT 继续写 |
| AI Workspace | `workspace_id` 标识 AI 使用与计费隔离单位 | Go Billing 的 Workspace 领域 | 关联 Merchant/Shop 必须显式绑定或成员关系，绝不默认等同 |

一个主体可以同时是 Customer、多个 Shop 的成员、PERSONAL Workspace Owner 和 ORGANIZATION Workspace Member。不同身份叠加不意味着跨对象授权：访问某一店铺或 Workspace 必须重新判定该对象下权限。

## Workspace isolation

AI Workspace 是共享 AI API Key、余额、套餐、额度、订阅、账单的隔离单位，分为 `PERSONAL` 和 `ORGANIZATION`。

- PERSONAL：首次购买或调用 AI 服务时按需创建个人 Workspace，并建立 Owner Member；不是注册商城账号的前提。
- ORGANIZATION：显式创建共享 Workspace；Member 记录 `subject_id`、`workspace_id`、动态角色及有效状态。成员变更由 Billing 的授权边界管理，不依赖请求体或 Keycloak 店铺角色。
- Billing Account：归属于一个 `workspace_id` 的 AI 计费账户语义，保存该隔离范围内余额、套餐、额度、订阅与账单关系；不是商家应收或提现账户。目标模型不据此承诺新增物理表。
- API Key：验证 Key 哈希、状态和权限后解析唯一 `workspace_id`；关联签发主体 `subject_id` 以审计，与 Member/Billing Account 相连。无效、撤销或越权 Key 失败关闭，不接受客户端另选计费 Workspace。
- 普通商城买家不需要 Workspace；仅购买实体商品不创建 AI 账户。混合结算中的 AI 行需在确认付款前由 Billing 返回可授权的目标 Workspace 绑定快照；实体行不附加虚构 Workspace。
- 商家购买 AI 服务通过显式成员或绑定关系关联 Workspace。ShopMember 身份不能自动获得 AI 账单、API Key 或余额访问权。

| Role | Workspace scope | Allowed capability | Denied capability |
|---|---|---|---|
| Owner | 有效 Member 对应 Workspace | 管理成员和 API Key、查看余额套餐与账单、发起 AI 购买 | 越过 Billing 账本规则或读取别的 Workspace |
| Developer | 有效 Member 对应 Workspace | 按授权管理/使用 API Key、调用 AI、读取获准的调用记录 | 管理成员、擅自改余额或读取受限账单 |
| Billing Viewer | 有效 Member 对应 Workspace | 只读余额、套餐和账单 | 发起扣款、签发 Key、调用 AI 或变更成员 |

能力分配为后续接口验收下限；实际 Key scope 仍应最小化。API Key 热路径保留，Billing 权威预扣与结算不被 Keycloak 网络调用取代。

## Legacy tenant mapping

旧 `tenant_id` 仅映射 AI `workspace_id`。禁止通用 tenant 所有者。不能继续让同一个 `tenant_id` 表示买家、商家、店铺或泛化商城租户。

- 当前 AI Billing、API Key、Agent 会话和计费数据中的旧 Tenant 语义收窄为 AI Workspace。迁移阶段物理列名可以暂时保留；领域模型、契约和新增代码统一使用 `workspace_id`，数据迁移完成后另做物理重命名。
- 商城订单的消费者归属使用 `buyer_subject_id`（引用 `subject_id`），卖方使用 `merchant_id`、`shop_id`；不以 AI `tenant_id` 作为订单所有者。
- 旧开发数据若只有 Tenant 没有可验证的人类身份关系，不得猜测 ShopMember 或订单买家。R4 合并后开发数据可重建/Seed，R4 基准 Fixture 保留；不在本任务运行迁移脚本。
- 旧 API Key 到 Workspace 的映射必须唯一并可审计；冲突、缺失或撤销关系失败关闭并进入修复清单，不回退到请求体 ID。不设计面向生产的长期双格式兼容或双写。

## Identity derivation

任何 `workspace_id` 从已验证的 API Key、JWT 成员关系或服务上下文推导；不能信任客户端请求体。JWT 主体由验签得到，而对象范围由领域数据库确认，两者缺一不可。

- 买家：从 JWT `sub` 取 `subject_id`，Trade 读取 Checkout/MerchantOrder 的 `buyer_subject_id` 判断归属。
- 店铺：以候选对象 ID 查询 Catalog 或 Trade 的 `shop_id`，Commerce Core 重查 Shop → Merchant、有效 ShopMember 与领域角色；请求体 `merchant_id`/`shop_id` 不能覆盖它。
- Workspace：候选 Workspace 必须与 API Key 或有效 Member、Billing Account 相符；内部代理上下文还要绑定获准主体、对象、Audience 和期限。
- 评论和会话：Review 重查已购资格；Messaging 重查当前参与者及屏蔽/治理状态。统一服务凭证不能代替对象权限。
- Agent：只转交结构化意图，模型传入的主体/商家 ID 绝不是身份来源；写操作遵循[授权矩阵](authorization-matrix.md)的确认协议。

## Stable identifiers

| Identifier | Meaning | Authority |
|---|---|---|
| `subject_id` | 已验证 Keycloak `sub`；自然人或服务主体的稳定身份 | Keycloak；领域服务验证发行者/Audience 后引用 |
| `workspace_id` | PERSONAL/ORGANIZATION AI 隔离单位；旧 AI Tenant 的唯一目标语义 | Go Billing / Workspace 关系 |
| `merchant_id` | 商家经营主体标识 | Commerce Core / merchant |
| `shop_id` | 店铺标识，权威关联 `merchant_id` | Commerce Core / merchant |
| `allocation_id` | Trade 向 Go Seckill 划拨活动库存的稳定凭据；不是资金分摊 ID | Trade / Inventory 创建；双方契约与对账引用 |
| `reservation_id` | Go Seckill 在指定划拨下创建的秒杀预留标识 | Go Seckill；Trade 幂等落单与释放引用 |
| `checkout_id` | 跨商家平台结算单，唯一买家归属与支付范围 | Trade / Checkout |
| `merchant_order_id` | Checkout 下的商家子订单，不跨经营主体 | Trade / Order |
| `fulfillment_group_id` | 子订单中按 physical/AI-credit/subscription 区分的履约组 | Trade / Fulfillment |
| `refund_id` | 稳定退款业务意图；关联售后、订单项、数量和金额 | Trade / AfterSale 与 Payment；渠道/Billing 对账引用 |

`orderNo:lineNo` 是已批准 AI 履约幂等格式：Order 的稳定业务单号与不可变订单行号。它与 `merchant_order_id`/行定位一一映射，不使用消息 ID 替代；本任务不指定编码格式或物理字段。

## Review Focus

- 验收：`test_identity_model_forbids_generic_tenant_owner`；`make verify-platform-plans` 仅证明规格结构完整，不证明 JWT、数据库或 Key 实现正确。
- 检查零 Workspace 普通买家、一个主体多个店铺和 Workspace、成员撤销、伪造请求体 ID、旧 Tenant 冲突的失败关闭。
- 对照[商城聚合](commerce-aggregate-model.md)、[状态机](state-machines.md)、[授权矩阵](authorization-matrix.md)检查术语一致；未冻结的 R4 字段/运输绑定不在这里预填。
