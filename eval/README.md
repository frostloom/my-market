# eval/ — 当前保留的评测数据

`eval/` 只保留当前 AI 客服回归测试实际读取的数据集；历史运行报告、批次记录和旧评测工具已清理，需要时从 Git 历史查阅。

## 当前目录

| 目录 | 内容 | 使用方 |
|---|---|---|
| `eval/ai-gateway/cases/` | 35 条客服离线功能用例（意图、确认、安全、回复清洗、订阅额度、澄清） | `services/agent/tools/eval` 默认用例目录 |
| `eval/ai-gateway/intent-suite/` | 1220 条意图路由样本与对抗子集 | `services/agent/tools/eval -suite intent`、`services/agent` 可选 JEV 诊断 |
| `eval/ai-gateway/contracts/2026-10-09-customer-service-v1/` | 冻结客服意图契约数据与样例 | `services/agent/agent/intentsuite_contract_test.go` |

## 约定

- 新评测数据按域放入 `eval/<domain>/` 并附 README 说明口径。
- 运行报告写入 `eval/ai-gateway/reports/`，该目录不提交；需要长期留档时另行评审归档方式。
- `eval/ai-gateway/` 下需保持字节稳定的数据由根 `.gitattributes` 标记为 `-text`。
- `eval/ai-gateway/contracts/2026-10-09-customer-service-v1/` 是冻结归档，目录内容按 `archive-manifest.json` 保持字节不变；其中 README 和 `manifest.json` 记录的历史文档与脚本路径属于归档来源，旧文档已清理，需要时从 Git 历史查阅。
