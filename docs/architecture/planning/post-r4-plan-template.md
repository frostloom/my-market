# R4 后子计划物化模板与失败关闭门禁

> 状态：pre-R4 模板；未读取最终 Freeze Manifest 实例，未物化任何实现计划，禁止据此实现。

## Global Constraints

- 第一动作必须读取实际合并后的 Freeze Manifest，不先抄历史报告、候选 R4 设计或旧测试数量。[R4 门禁](../migrations/R4-rocketmq-merge-gate.md)及其 [Schema](../migrations/r4-freeze-manifest.schema.json)是结构/证据权威；结构合法仍不证明业务验收完成。
- 在 R4 合并、验收及最终证据复核之后，获授权执行者从最新 main 建实现分支。本文不授权创建分支、worktree、工程、契约、数据迁移或提交。Phase 1 基线/小评测，Phase 2 身份/契约，Phase 3 三个 Java 部署单元，Phase 4 对等验收后替换旧 Go 普通商城；不替换 R4 Go 秒杀。
- 真实契约按 `contracts/proto/{ai,commerce,common}`、`contracts/async/{ai,commerce}`、`contracts/bindings`、`contracts/openapi/{customer,operations}`；`docs/contracts/*` 是评审草案，不是冻结输入。稳定 ID 和领域权限按 `docs/specs/*.md`，不重新引入通用 tenant 所有者。
- engineering 块声明物化要求，不提供候选 SHA/字段号/框架版本。

```engineering
{
  "first_read": "Freeze Manifest",
  "base_sha": "manifest.git_sha",
  "manifest_checksum": "raw-byte SHA-256",
  "r4_owned_digest": "full census digest recomputed from the frozen tree",
  "bindings": ["real files", "signatures", "field numbers", "versions", "test class/method", "Run", "fixtures", "prerequisites", "cleanup"],
  "reject": ["non-ancestor r4_base_sha", "R4-owned hash drift", "placeholders", "RED/GREEN without Run", "Review Focus without owner"],
  "authorization": "no implementation before materialization PASS"
}
```

## Freeze input ledger

按实际原文建立只读 ledger，不增加 Manifest Schema 属性。`r4_base_sha` 是后续计划字段，取自 Manifest 的 `git_sha`，不是另一个 Manifest 属性。

| Plan field | Exact binding obligation |
|---|---|
| manifest_path / manifest_sha256 | 本 checkout 内真实 Manifest 文件及原始字节 SHA-256，禁止凭文件名推断已冻结 |
| r4_base_sha | Manifest.git_sha 的最终 40 位合并 SHA；确认对象存在且是当前 HEAD 祖先 |
| r4_owned_digest | 物化器对 R4 基线 SHA 全部 tracked 文件（含生成物/go.sum/配置/脚本）重算的 census 摘要：每行 blob id + 两个空格 + 相对路径 + LF，按 UTF-8 路径字节序排序后取 SHA-256；摘要绑定整份 census，计划里不内嵌路径→hash 映射，避免同一份 census 在每个计划里重复两遍；核对时以冻结 commit 的 blob id 重算，工作区漂移由对冻结 commit 的一次 diff 判定，不用只列两三个文件规避 |
| schema_files / proto_files | 非空、无重复的冻结相对路径集合；同门禁算法按 UTF-8 路径字节序排序，每行 hex_sha256 + 两个空格 + 相对路径 + LF，重算集合摘要与 Manifest 对比；单文件 go.sum 直接原始字节 SHA-256 |
| versions | 物化后 exact pinned 的工具/框架/镜像清单；Java 21 固定，Spring Boot/MyBatis/Flyway/RocketMQ 精确版本此时才选定；所有实际生成器含 Buf/protoc/Go/Java/OpenAPI/TS 必须登记，不能 latest 或范围 |

完整 census 保守保护最终 R4 快照；非 R4 资产可由 owner 签收独立清单，但不得从必核对的 R4-owned 输入删除路径。获授权的路径/行为迁移在计划 PASS 后另做独立变更，以保存矩阵逐项验收，不能拿 drift 后的摘要反填“原基线”。每次开始实现前重跑 preflight；实现后差异须与批准改动集对照，不声称原 hash 仍相同。

Manifest 的 topic/group/image、test_commands/test_results、known_limits、rollback_entrypoints 均原文读取。必测 FAIL/NOT_RUN/UNVERIFIED、缺退出码或证据保持阻断；非阻断已签收限制另记 owner/依据，不静默豁免。机器 preflight 不验证远端是否合并、证据真实性或所有运行条件，需独立审查。

## Task binding table

每个任务用下表逐项绑定；Markdown 人读计划与只读门禁的 JSON ledger 一一对应，不把草案标记当实现输入。

### Ledger skeleton

以下是**说明性骨架**，不是可执行计划、不是 Manifest 实例。未阅读物化器源码的作者照此逐键填写即可产出结构合法的 ledger；每个值仍须替换为真实绑定，任何 `...`/`corresponding tests`/TODO/待冻结绑定都会使物化失败。门禁只读 `post-r4-plan` 与 `post-r4-provenance` 两个 fence。

```post-r4-plan
{
  "format": "post-r4-plan/v1",
  "status": "POST-R4 MATERIALIZED",
  "manifest_path": "真实 Manifest 相对路径",
  "manifest_sha256": "64 位小写 hex：Manifest 原始字节 SHA-256",
  "r4_base_sha": "40 位小写 hex：Manifest.git_sha",
  "r4_owned_digest": "64 位小写 hex：从冻结树重算的完整 census 摘要",
  "schema_files": ["真实冻结 Schema 相对路径"],
  "proto_files": ["真实冻结 Proto 相对路径"],
  "versions": {"Spring Boot": "三段精确版本", "MyBatis": "三段精确版本", "Flyway": "三段精确版本", "RocketMQ": "三段精确版本"},
  "tasks": [
    {
      "id": "T1",
      "files": [{"path": "真实相对路径", "action": "read"}],
      "signatures": ["精确签名文本"],
      "field_numbers": {},
      "test": {
        "path": "真实测试文件相对路径",
        "class": "测试类或 Go package/suite",
        "method": "精确方法名或 parent/subtest",
        "symbols": {"class": "existing", "method": "planned"},
        "signature": "精确方法声明（含参数）",
        "assertions": [{"expression": "表达式", "expected": "期望值"}]
      },
      "fixtures": [{"path": "真实相对路径", "action": "read"}],
      "prerequisites": ["纯单元：无外部服务"],
      "cleanup": "精确清理命令",
      "steps": [
        {"phase": "RED", "Run": "精确测试命令", "expected": "FAIL：目标断言"},
        {"phase": "GREEN", "Run": "精确测试命令", "expected": "PASS：目标断言"}
      ]
    }
  ],
  "review_focus": [{"case": "唯一 Focus case", "owner": "T1", "test": "类.方法", "command": "等于 owner GREEN Run 的精确命令"}]
}
```

物化器会在输出中追加只读来源块，作者不得自填（模板含该 fence 即失败关闭）：

```post-r4-provenance
{
  "manifest_path": "由物化器从 ledger 复制",
  "manifest_sha256": "由物化器从 ledger 复制",
  "r4_base_sha": "由物化器从 ledger 复制",
  "r4_owned_digest": "由物化器从 ledger 复制"
}
```

| Required binding | Materialized content |
|---|---|
| id / files | 唯一 task ID；每个真实相对文件路径及 read/edit/create 动作。已有文件必须存在，create 只能用于未存在目标且父目录真实存在；后续目录创建需先独立工程任务物化，不写通配路径 |
| signatures / field_numbers | 精确现有或批准新增签名、Proto 字段→正整数号；保留/删除号兼容检查与源契约 diff。非 Proto 任务以 field_numbers 空映射明确不适用，不虚构编号 |
| test | path、class、method 和 symbols（class/method 各标 existing/planned）；existing 核查源码，planned 添加到已有 suite 时文件绑定 edit，新文件才绑定 create。planned 必填精确 signature（方法和参数）及 assertions 数组（expression/expected），绑定 RED/GREEN Run；Go class 可为 package/suite；另填 parent_function（如 TestGuard）和可选 subtest_selector（如 rejectsDuplicate），method 必须等于 parent 或 parent/subtest。signature 文本含 parent 的 `*testing.T` 声明，子测试仅接受两种字面量绑定：`t.Run("<selector>", func(...))` 直接参数，或 literal table 中字段名严格为 `name`/`Name` 的条目（keyed 形式必须恰好是 `name: "<selector>"`/`Name: "<selector>"`，positional 形式必须是该字段位置上的单个字符串字面量）等于该 selector，且该 table 被 `for _, v := range` 或 `for i, v := range` 遍历、`t.Run(v.name, ...)` 传入该字段；`[]string{"<selector>"}` table 需每项为单个字符串字面量并 `t.Run(v, ...)`。表的关键字段不是 `name`/`Name`（如 `label`/`want`）时必须改字段名或改写计划，positional 非 name 字段同样不绑定。计算值（`"x" + suffix`、`wrap("x")`）、`for i := range` 的索引变量、注释、`t.Log`/`t.Fatal`/`t.Errorf` 消息、断言字符串、未参与 Run 的 table、传给 Run 的非 name 字段一律不算绑定；无法精确表达的写法必须改写为上述形式，不能靠歧义接受。Run 的 -run（或 `--run`）必须属于实际 `go test` 命令：整条命令只能有一个 `go test` 调用（可带环境变量赋值、`env VAR=...` 或 `time` 前缀），且它恰好带一个带值的 `-run`；分号、逻辑与或、管道分段中其它命令（printf/tee 等）或注释里的 `-run` 无效，`-run` 后无值直接失败。按控制者裁定不计数括号、不遍历或跳过作用域，不证明 literal 属于哪个函数/嵌套 callback；普通块、if、for、回调、literal table-driven 和 gofmt 空白均允许。existing 检查该文件的父声明及同样两种绑定形式。前端为 suite/case |
| fixtures | 每项真实路径及 read/create 动作，记录来源/hash、固定时钟、种子、稳定业务 ID；新 fixture 在计划写明内容/断言，不使用真实支付或付费模型 |
| prerequisites | 非空具体服务/版本/owner/run/隔离资源和启动检查；纯单元明确无外部服务，不用通用“启动依赖” |
| cleanup | 精确清理命令或显式无资源的可执行检查命令；核验 owner、pending/ACK/未知效果后仅清本 run，不删历史/共享资源 |
| steps | 分开的 RED/GREEN 各含 Run 和 expected；REFACTOR/全回归也要精确 Run；RED 记录真实失败断言，不用缺编译器或服务跳过充当目标失败 |
| review_focus | 每个 Focus case 绑定唯一 owner task ID 与精确 test；owner 不得空白或不存在，不能把审查项写在无人负责的附录 |

测试共置与顶层跨服务归属按[测试金字塔](../testing/test-pyramid.md)；真实 Run 指定 cwd/服务环境及 class.method 或 package/Test 定位。每阶段先规格、验收、RED、GREEN、REFACTOR、独立规格/代码审查，再契约/集成/E2E/负载/故障/恢复门禁。每条测试命令记录 stdout/stderr、exit、hash、未验证项；提交/推送/合并另需用户授权。

## Materialization gate

- 首先核验 Manifest 原文 SHA-256 和最终 SHA，运行 `git merge-base --is-ancestor` 检查 r4_base_sha 与当前 HEAD；返回非 0、未知 SHA、候选 SHA 冒充合并都失败关闭。每个 R4-owned 文件完整 census 与原始 hash 对照，丢失/新增清单缺项/漂移阻断；Schema/Proto 集合及 go.sum 摘要必须匹配。
- 剩余独立占位 `...`、`corresponding tests`、TODO/TBD/待冻结绑定/占位值、无真实路径或精确版本均使物化失败；占位检查作用于整个 JSON ledger（含 Run），不能只扫正文某一节。只在 signature/signatures 中识别 Java 泛型类型（如 `List<Order> queryOrders(SubjectId subjectId)`），只在 go test/build 命令上下文允许具体递归包参数（如 `go test ./pkg/importguard/... -run TestGuard -count=1`、`CGO_ENABLED=0 go build ./...`）；未知尖括号 token、独立省略号或 `queryOrders(...)` 仍阻断。本文禁用字符串是模板解释，不是物化残留许可。
- exact versions 使用工具自身具体 release 语法：Gradle/protoc/Go 可用两段或三段数字，Java/JDK 可用发行主版本或补丁版本及具体数字 build（如 `21.0.8+9`），不允许 `+latest` 或 `+9-SNAPSHOT`，常规 semver 工具/框架要求三段；明确 RC/M/alpha/beta 编号可评审，snapshot/nightly/dev/main/latest、范围和动态标识禁止。release 字符串通过不证明 artifact 不变，需实际 registry 校验并记录校验和/镜像 digest；工具清单仍须完整，不能用别的工具版本冒充。
- RED 与 GREEN 缺任一阶段、任一阶段无 Run、空 Run、测试定位缺 class/method、Fixture/前提/cleanup 缺失，以及 Review Focus 行无 owner 或 owner task 不存在，均 FAIL 并禁止实现。禁止“先实现再补 Run”。实际测试签名、字段号与 Run 能否执行仍需独立源码/规格审查，preflight 不执行 shell Run。
- 只读入口：在未来实际 checkout 运行 `python3 tools/verify/platform_plan_docs.py --materialized-plan <真实ledger.json路径> --repo <真实checkout路径>`；参数必须替换为真实文件/目录。exit 0 才代表本地绑定 preflight PASS；不代表测试已 GREEN、运行验收完成、远端 main 已合入或获得实现/提交授权。本任务不创建 ledger 实例或运行产品命令。
- 离线结构入口仍为 `make verify-platform-plans`。结构门禁只能验证模板/规范要求；无 Manifest 时不能假造 r4_base_sha、Topic、Consumer Group、SQL 列、Proto 字段号或精确依赖版本。

### Accepted limitations

已接受的边界（accepted limitations）：Review Focus 所有权命令检查是 lexical（词法）preflight，不是 shell 解释器；不能透视 shell functions、aliases、nested eval 或 wrapper scripts 的实际行为。命令通过不证明所属测试确实执行或失败未被隐藏；真实执行环境、包装脚本与退出码仍须独立审查和运行取证，不据此放行业务或实现。

`normative` 块语法边界（三行）：(1) 每个块由 `subject` / `polarity` / `claim` 三个字段组成，`polarity` 只取 `require` 或 `forbid`，缺字段、未知字段或空值即失败关闭；(2) subject 词表是**封闭**的（closed subject vocabulary），新增 subject 必须同时做一次 validator edit（修改 `NORMATIVE_SUBJECTS` 与文档归属映射），不能只在文档里声明；(3) 只有四个领域文档（`docs/specs/*.md`）与 `contracts/README.md` 会被解析 normative 块，其他位置的 normative 块 **not parsed**（不被解析），因此不能作为不变量证据。

## Review Focus

| Focus case | Owner | Verification |
|---|---|---|
| Manifest 原文、祖先及 R4-owned 漂移 | 后续物化任务 | 缺失/非祖先/checksum/census 否定路径 |
| 真实测试定位与 Run | 每个实现 task | 逐条 RED/GREEN、fixture、前提、cleanup 源码审查 |
| 残留占位与无人负责审查项 | 子计划生成任务 | 全 ledger placeholder 扫描、Review Focus owner 映射 |

以上 owner 是模板责任角色；物化 JSON 的 owner 必须是实际 task ID。当前不声称任何 R4 最终绑定或子计划物化通过。
