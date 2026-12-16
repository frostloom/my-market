# AI 客服回归数据

本目录保留当前 AI 客服实现和测试仍在使用的数据。

- `cases/`：35 条离线功能用例，覆盖意图、确认、安全、回复清洗、订阅额度和澄清。`services/agent/tools/eval` 默认从 `../../eval/ai-gateway/cases` 读取。
- `intent-suite/`：1220 条意图路由样本与对抗子集。`services/agent/agent/jev_live_test.go` 在显式开启 `AGENT_LIVE_JEV=1` 的诊断中读取；`services/agent/tools/eval -suite intent` 也使用该目录。
- `contracts/2026-10-09-customer-service-v1/`：冻结的客服意图契约数据及 fixtures，供 `services/agent/agent/intentsuite_contract_test.go` 校验加载与证据保留逻辑。

运行方式：

```bash
cd services/agent
go run ./tools/eval                 # 运行 cases 离线回归
go run ./tools/eval -suite intent -mode http -base http://127.0.0.1:18080/portal -key sk-xxx   # 运行意图套件（需真实 agent 服务）
```

历史批次运行产物、旧版多轮评测与 Langfuse 评测记录已随仓库清理移除；需要复核时从 Git 历史恢复。报告默认输出到 `eval/ai-gateway/reports/`（已被 `.gitignore` 忽略）。
