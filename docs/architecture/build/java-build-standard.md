# Java / Go 构建工程规格

> 状态：pre-R4 规格；未创建 Gradle 工程，未选定框架精确版本，未执行 Java 验收。

## Global Constraints

- 权威为[目标架构](../../superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md) §13/14/16/17、[资产保存矩阵](../migrations/existing-assets-preservation.md)、[R4 门禁](../migrations/R4-rocketmq-merge-gate.md)。只规定后续工程，不修改产品、Proto、Schema、Compose 或 CI；本任务无提交。
- 根 `go.mod` 保留，继续单 Go Module，NO `go.work`。移动时 Go import、生成代码、Import Guard 与路径消费者原子更新；R4 Go 秒杀和 Billing/Outbox/Kafka 资产不重写。
- Java 21。全仓只有一个 Gradle Root：根 `gradlew`、`settings.gradle.kts`、`build.gradle.kts`、`gradle/libs.versions.toml`。不在服务目录另建独立 Root 或复合构建绕过版本目录。
- 以下 engineering 块是机器检查的规范值；解释性文字不覆盖它，重复、缺失、未知字段或错误值失败关闭。其他版本只在 R4 后获授权的工程物化中锁定，不用示例版本冒充选型。

```engineering
{
  "go_module": "root go.mod retained",
  "go_work": "forbidden",
  "java": 21,
  "gradle_roots": 1,
  "version_catalog": "gradle/libs.versions.toml",
  "deployable_module": "one per deployable",
  "domain_boundary": "packages + ArchUnit",
  "framework_versions": {
    "Spring Boot": "post-R4 materialization",
    "MyBatis": "post-R4 materialization",
    "Flyway": "post-R4 materialization",
    "RocketMQ": "post-R4 materialization"
  },
  "generator_versions": "exact pinned; latest forbidden"
}
```

## Module and package boundaries

初期每部署单元一个 Gradle Module，而不是每领域一个 Module。根 settings 显式 include 对应 `services/commerce/edge`、`commerce-core`、`trade-service`；目标目录里的 `modules/` 是领域组织，不新增部署单元或 Gradle Root。未来 analytics/query-api 仅有真实面板需求时才启用。Go Seckill 不被加入 Java 部署实现。

- Core 包隔离 account-profile、merchant、catalog、pricing、marketing、review、messaging；Trade 包隔离 cart、inventory、checkout、order、payment、fulfillment、aftersale、reconciliation。ArchUnit 验证无环依赖、领域外不可访问内部包、adapter 不倒灌 domain、Edge 不访问 Core/Trade 的 Mapper 或表。
- 每个领域只暴露明确 application/public 接缝。MyBatis Mapper 与 Flyway migration 归所属部署单元，不跨 Schema 写或 Join。Trade 单写库存/订单；Java 不直接写 Go Billing 表。`subject_id`、`workspace_id`、`merchant_id`、`shop_id`、`allocation_id`、`reservation_id` 延用[稳定 ID](../../specs/identity-workspace-model.md)和领域授权，不恢复通用 tenant 所有者。
- JUnit 5 单元/组件/ArchUnit 测试在该 Module `src/test/java`，Testcontainers 的 MySQL/Redis/MQ 接缝测试也在该 Module，不搬到顶层 tests。包的可见性和违规 import 哨兵先 RED 再 GREEN；编译成功不能替代领域边界负测。
- `libs/java/{security-starter,grpc-starter,telemetry-starter,outbox-starter,test-support}` 只有至少两个真实消费者后才抽取；它们是共享库，不是部署单元。第一消费者先用服务内实现，禁止泛化成重写已有 Go 公共资产的任务。

## Versions and reproducibility

Spring Boot/MyBatis/Flyway/RocketMQ 的精确版本全部 deferred to post-R4 materialization，不在本文 pin。后续读取 Freeze Manifest 的实际 Broker/SDK/契约和测试基线，验证 Java 21 兼容、数据库驱动、协议、漏洞与工具链，再把唯一精确版本写到版本目录并锁依赖。Gradle Wrapper、JDK 发行版/补丁与镜像 digest 也由物化绑定；不能在构建时自动选版本。虚拟线程只作为明确配置/评测变量，不默认声称性能收益。

## Flyway baseline

- Baseline 针对冻结 SQL 文件集合与 checksum 清单制定，不用空库自动 baseline 覆盖 R4 已有结构；`baselineOnMigrate` 不自动开启。新库 fresh、R4 fixture 升级、重复 migrate 幂等、不兼容/部分布局、checksum 漂移均有 Testcontainers 负测，失败关闭并保留诊断。
- 区分可重建目标开发数据与原位保护的 R4 基准 Fixture。转换脚本读取最终 Schema 后才绑定真实路径、列、版本与断言；不承诺未上线历史活动长期兼容，不改写 R4 历史证据。Flyway validate 先于迁移；修复/repair 不作为 checksum 错误的自动后门。
- migration 文件、顺序、回滚或前向修复、所有权与清理命令在[后续计划模板](../planning/post-r4-plan-template.md)物化；Migration Job 成功与应用 readiness 分开验证。

## Generated code

- 源契约以 `contracts/proto/{ai,commerce,common}`、`contracts/async/{ai,commerce}`、`contracts/bindings`、`contracts/openapi/{customer,operations}` 为目标；[docs/contracts 草案](../../contracts/README.md)不可直接生成。源 Proto/字段号、Go/Java 包映射与插件参数待冻结绑定。
- Buf、protoc、Go/Java gRPC/protobuf/OpenAPI 生成器及容器必须使用精确 pinned 版本或不可漂移 digest，禁止 `latest`、版本范围和动态解析。先记录实际工具版本，再生成并检查 diff、兼容和消费者构建。禁止手改生成物；Go 输出目标 `gen/go`，Java 输出所属 Module 的 build generated sources，由源契约再生成。
- 当前根 Makefile 的 proto 工具默认值仍是 `latest`：这是历史生成入口欠账，不代表本规格许可；本次只修改文档验证 target，不改或运行 proto。后续契约原子迁移必须消除此默认值并验证锁定，不能拿本文 PASS 当作工具已固定。

## Review Focus

| Focus case | Owner | Verification |
|---|---|---|
| Go 单 Module / 单 Gradle Root / 每部署单元一个 Module | 后续工程物化任务 | 根配置、目录清单与故意违规 Root 哨兵 |
| 包边界与单写权威 | 对应领域任务 | 精确 ArchUnit 类/方法、跨域 Mapper 负测 |
| Baseline 与生成一致性 | 契约/迁移任务 | fresh/upgrade/repeat/incompatible、双语言再生成、checksum |

本文验证只跑 `make verify-platform-plans` 与离线 unittest；不证明 Gradle、Java、数据库或运行服务已就绪。RED/GREEN 真正命令需在物化时绑定，详见[测试金字塔](../testing/test-pyramid.md)。
