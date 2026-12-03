# Kustomize 部署权威规格

> 状态：pre-R4 文档标准；无 Manifest/Chart 脚手架，未部署或验证集群。

## Global Constraints

- [设计](../../superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md) §13/14/16/17 要求 Kustomize 为自有应用单一权威；Helm only for third-party charts。禁止为同一 first-party app 同时维护 Helm 与 Kustomize 模板。现有 Compose/Docker/Langfuse 部署依[保存矩阵](../migrations/existing-assets-preservation.md)原位保留，本次不动。
- `deploy/kustomize/{base,components,overlays}` 是目标目录，不是已存在部署。单机可部署性 Phase 1 前置；HA/弹性/灾备 Phase 8 后置，不把“后置”当作无最小 Probe/Manifest 的理由。
- 工具生成版本必须 pinned，禁止 `latest`；Kustomize/kubectl 版本、渲染兼容范围、镜像平台/digest 在 R4 后工程物化统一绑定，不在此预填。

```engineering
{
  "first_party_authority": "Kustomize only",
  "helm": "third-party charts only",
  "root": "deploy/kustomize",
  "layout": ["base", "components", "overlays"],
  "minimum": ["Deployment", "Service", "startupProbe", "readinessProbe", "livenessProbe", "Migration Job"],
  "deployability": "Phase 1",
  "ha": "Phase 8",
  "generator_versions": "exact pinned; latest forbidden"
}
```

## Layout and authority

base 按部署单元组织最小对象；components 只供实际复用能力；overlays 只放环境差异的 patch、资源与引用。根渲染输入唯一，不用 shell/Helm 脚本在旁生成另一套 first-party 权威。第三方数据库/Broker/Keycloak 等必要 Chart 的 chart version、values、release 与镜像摘要另存清单，不能以 third-party 例外给自有 app 建 Chart。`deploy/langfuse` 历史 deployment/runtime-validation 不改写或重复部署。

## Minimum deployability

- 每自有部署单元包含 Deployment、Service、startupProbe/readinessProbe/livenessProbe 及资源 requests/limits、非 root security context、配置/Secret 引用、确定镜像 digest。Probe 不依赖写业务消息；startup 允许冷启动，readiness 验证能否接单，liveness 不把普通外部依赖故障变成重启风暴。
- Migration Job 与应用 rollout 分离：先 Flyway validate/迁移，成功后应用 ready；checksum、部分 Schema、迁移失败关闭，阻断发布且保留日志。不靠应用副本各自并发执行 DDL；Job 幂等/锁、超时、失败重试预算、权限、清理需真实测试。Job exit 0 不代替业务回归或 MQ ACK 证明。
- 最小前置验收是 pinned 工具渲染、对象 schema 校验、专用环境 server dry-run、启动/Service DNS/Probe、迁移失败阻断、应用停起后的依赖恢复。Run、namespace、owner/run 标记、镜像/hash、fixtures、前提与 cleanup 在物化后绑定；当前不运行 kubectl 或创建资源。
- Secret 不入库，不在日志/计划写 token；内部 RPC 仍校验服务身份/Audience/对象权限。Service DNS 不等于认证。Kafka 保留 Billing 已提交事实；RocketMQ 唤醒商城 SQL 意图，路由配置须读实际 Freeze Manifest，健康探针不能证明业务切换。

## Later HA and rollback

Phase 8 再验证 HPA、PDB、拓扑分布、NetworkPolicy、mTLS、Broker/数据库副本和容量、备份恢复 RPO/RTO。Phase 1 单副本或本机启动不外推生产 HA、TLS、容量或真实支付；known_limits 必须显式保留。回滚优先停止入场、核对耐久意图/SQL、兼容前向修复或冻结版本；不自动降级到 Kafka、反向 DROP DDL、删 topic/volume 或还原库存快照。开发环境可重建，R4 基准 fixtures 与历史证据不可删除。

## Review Focus

| Focus case | Owner | Verification |
|---|---|---|
| first-party 单权威 | 部署物化任务 | 唯一渲染入口、禁止 parallel chart 负测 |
| Probe 与 Migration Job | 服务/迁移任务 | ready/unready、SQL checksum/DDL 失败阻断 |
| Phase 1 可部署与 Phase 8 HA 区分 | 阶段验收任务 | 最小运行证据、HA 未验证项和恢复门禁 |

当前 `make verify-platform-plans` 只检查本文约束，不表示 Kustomize/集群/迁移已通过。
