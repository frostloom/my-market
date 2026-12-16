# 多语言测试金字塔与证据归属

> 状态：pre-R4 测试规格；未执行产品测试或建立测试脚手架。

## Global Constraints

- 以[设计](../../superpowers/specs/2026-12-01-AI商城平台演进与多语言微服务-design.md) §13/17 为权威。单元/组件/Testcontainers 测试与源码共置；顶层 `tests/` 只放跨服务系统套件；`eval/` 独立于 tests 并保留当前回归数据。
- 旧 Go Billing/Outbox/Kafka/Agent、OTLP/Langfuse/Workbench 和 R4 秒杀正确性测试是保留基线，不以 Java 或统一框架为借口删除。开发数据可重建，R4 基准 fixture/历史证据不改写。
- 先实际 RED、再最小 GREEN、REFACTOR 回归；运行结果与文档结构验收分开。独立规格/代码审查仍是后续门禁，本次只做自审。

```engineering
{
  "unit": "colocated",
  "component": "colocated",
  "Testcontainers": "colocated",
  "top_level_tests": "cross-service system suites only",
  "eval": "separate; retained",
  "system_suites": ["system", "e2e", "load", "chaos", "compatibility"],
  "skip": "unverified; not PASS",
  "java_test_stack": ["JUnit 5", "Testcontainers", "ArchUnit"]
}
```

## Ownership and evidence

| Layer | Location | Authority and negative evidence |
|---|---|---|
| 单元 | Go `_test.go` 紧邻 package；Java 同 Module `src/test/java`；前端 app/package src 共置 | 无外部依赖的领域条件、版本、金额、时间边界；坏输入、重复、终态 |
| 组件 | 同服务/Module/app/package | handler/application + fake adapter，鉴权/越权、失败回滚、ArchUnit 违规 import 哨兵 |
| 契约 | 单服务消费者测试共置；跨语言/跨服务套件 `tests/compatibility` | Proto/async/OpenAPI 兼容、真实生成一致性、Principal 来源、稳定 ID 和单写权威；不是 docs/contracts 草案编译 |
| 集成 | 同 Module `src/test/java` JUnit 5 + Testcontainers；Go 对应包的依赖测试共置 | MySQL/Redis/MQ 真实依赖，fresh/upgrade/checksum、事务与 ACK 丢失；单服务集成不能迁到顶层 tests |
| 系统 / E2E | `tests/system`、`tests/e2e`，只跨服务 | Playwright Customer/Operations 与 Java/Go、支付 fake/owned Billing、充值/月卡、消息重复/迟到、对象权限；不访问真实支付/付费模型 |
| 负载 | 跨服务 `tests/load` 与 `tools/*loadtest` | 正确性断言 + 资源/预热/至少五次独立 run；QPS 不替代库存/资金/ACK 验证 |
| Chaos | 跨服务 `tests/chaos` | Broker/consumer/数据库停机、外部效果已发生但本地 mark 失败、恢复/排空；原文与未知结果保留，不盲目 Release |
| Eval | 独立 `eval/`；保留 `eval/ai-gateway` 客服回归数据 | Prompt Injection、越权、确认令牌重放、脱敏与 Langfuse 关联；保留当前数据集，新 run 写新证据，历史运行产物按清理结果维护 |

每次测试记录真实 cwd、SHA/未提交文件摘要、工具/镜像版本、owner/project/run、开始结束时间、精确类/方法/参数、fixtures、依赖前提、退出码和原始证据路径/hash。SKIP、NOT_RUN、UNVERIFIED 不算 PASS；缺依赖跳过需披露并阻断对应必测。fake 与真实依赖、缩时 fixture 与真实截止、单 Broker 与生产 HA 范围分开，保留已知失败且不扩大。

## Test binding and cleanup

后续每任务必须绑定[物化模板](../planning/post-r4-plan-template.md)中的真实文件、测试类/方法、RED/GREEN 的 Run 命令、expected failure/assertion、fixture、prerequisites、cleanup。文件动作与符号状态分开：已有 suite 文件绑定 edit，新文件绑定 create；`test.symbols` 必须分别将 class/method 标为 existing 或 planned。existing 符号核查源码存在；planned 方法允许加在已有共置 suite 中，但必须给出声明该方法/参数的精确 signature、非空 assertions（expression/expected），以及选择该方法的 RED/GREEN Run。planned 符号不得绑定只读文件，也不能把已有文件冒称 create。Java 同一个部署 Module 下测试目录；Go 禁新 go.work；前端只两个应用/共享包。

Testcontainers 使用 pinned 镜像 digest、随机专用 schema/topic/group、非生产凭据与所有权标签；无依赖时不假成功。cleanup 只清本 run 已核验所有权资源，先检查 pending/outbox/ACK/未来 due/未知 effect 已收敛；禁止删共享 Topic、offset、卷或旧失败 evidence。清理失败必须保留退出码/未验证项，不能掩盖测试失败。

## Review Focus

| Focus case | Owner | Verification |
|---|---|---|
| 共置及顶层只跨服务 | 对应工程任务 | 路径清单、测试任务配置、错放负测 |
| 保留旧基线与未知失败 | 回归任务 | Freeze Manifest 命令重跑及新增断言，不删 SKIP |
| RED/GREEN 与隔离清理 | 子计划 owner | 精确 Run、fixture/hash、依赖和清理结果 |

当前只执行 `python3 -m unittest tools.verify.tests.test_platform_plan_docs -v` 与 `make verify-platform-plans`；不从文档 PASS 推断 Java/前端/K8s/业务接缝已验收。
