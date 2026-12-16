"""Offline structure checks for pre-R4 planning documents (stdlib only)."""
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

from tools.verify.platform_plan_docs import validate_documents


ROOT = Path(__file__).resolve().parents[3]
SCRIPT = ROOT / "tools/verify/platform_plan_docs.py"
PLAN = ROOT / "docs/superpowers/plans/2026-12-01-R4前设计与验收准备.md"
R4_GATE = ROOT / "docs/architecture/migrations/R4-rocketmq-merge-gate.md"
R4_MANIFEST_SCHEMA = ROOT / "docs/architecture/migrations/r4-freeze-manifest.schema.json"
ASSET_MATRIX = ROOT / "docs/architecture/migrations/existing-assets-preservation.md"
PATH_MOVE_CHECKLIST = ROOT / "docs/architecture/migrations/path-move-checklist.md"
IDENTITY_MODEL = ROOT / "docs/specs/identity-workspace-model.md"
COMMERCE_MODEL = ROOT / "docs/specs/commerce-aggregate-model.md"
STATE_MACHINES = ROOT / "docs/specs/state-machines.md"
AUTHORIZATION_MATRIX = ROOT / "docs/specs/authorization-matrix.md"
DOMAIN_DOCUMENTS = (IDENTITY_MODEL, COMMERCE_MODEL, STATE_MACHINES, AUTHORIZATION_MATRIX)
STABLE_IDENTIFIERS = (
    "subject_id", "workspace_id", "merchant_id", "shop_id", "allocation_id",
    "reservation_id", "checkout_id", "merchant_order_id", "fulfillment_group_id", "refund_id",
)
MACHINES = ("Order", "Payment", "Fulfillment", "AfterSale", "Coupon", "Review", "Conversation")
REQUIRED_MACHINE_COMMANDS = {
    "Order": ("ConfirmCheckout", "CloseUnpaid", "ReconcileLatePayment", "CompleteOrder"),
    "Payment": ("ConfirmSuccess", "RecordUnknownResult", "ConfirmFailure", "ConfirmCancel", "ReconcileContradictorySuccess"),
    "Fulfillment": ("ConfirmAIDelivery", "RecordDeliveryUnknown", "CancelUnexecutedGroup"),
    "AfterSale": ("RequestAfterSale", "ApproveAfterSale", "RecordRefundUnknown", "ConfirmRefund"),
    "Coupon": ("ClaimCoupon", "LockCoupon", "RedeemCoupon", "ExpireCoupon", "CompensateCouponAfterRefund"),
    "Review": ("SubmitReview", "ReplyAsMerchant", "HideReview", "RemoveReview"),
    "Conversation": ("CreateConversationDraft", "SendMessage", "BlockConversation", "PurgeConversationContent"),
}
TRANSITION_COLUMNS = (
    "Prior state", "Command", "Guard", "Transaction writes", "Outbox", "Next state",
    "Terminal", "Idempotency key", "Compensation/reconciliation",
)
AUTH_COLUMNS = ("Role", "Operation", "Object scope", "Authoritative query source", "Guard/deny", "Audit")
DOMAIN_ROLES = (
    "Customer", "Shop Owner", "Shop Admin", "Shop Product Manager", "Shop Order Operator",
    "Shop Customer Service", "Platform Operator", "Platform Admin",
    "AI Workspace Owner", "AI Workspace Developer", "AI Workspace Billing Viewer",
)
# The four design-critical invariants and the polarity the normative block must
# declare. Prose outside ```normative blocks is explanatory and never parsed.
NORMATIVE_SUBJECTS = {
    "tenant-ownership": "forbid",
    "checkout-merchant-splitting": "require",
    "rocketmq-state-authority": "forbid",
    "request-body-identity": "forbid",
}
NORMATIVE_DOCUMENT_SUBJECTS = {
    IDENTITY_MODEL: ("tenant-ownership", "request-body-identity"),
    COMMERCE_MODEL: ("checkout-merchant-splitting",),
    STATE_MACHINES: ("rocketmq-state-authority",),
    AUTHORIZATION_MATRIX: ("request-body-identity",),
}


def normative_blocks(text):
    return re.findall(r"```normative\n([\s\S]*?)\n```", text)


def normative_entries(text):
    entries = []
    for block in normative_blocks(text):
        for chunk in re.split(r"\n\s*\n", block.strip()):
            entry = {}
            for line in chunk.splitlines():
                key, separator, value = line.partition(":")
                if separator:
                    entry[key.strip()] = value.strip()
            if entry:
                entries.append(entry)
    return entries


def first_normative_block(text):
    blocks = normative_blocks(text)
    return blocks[0] if blocks else ""
# Independent local acceptance assertions: prose in an appendix is not a substitute.
DOMAIN_RULES = {
    IDENTITY_MODEL: {
        "Identity authority": ("Keycloak", "标准 OIDC", "不自研认证协议", "基础平台角色", "ShopMember", "本地验签"),
        "Workspace isolation": ("PERSONAL", "ORGANIZATION", "Member", "Billing Account", "API Key", "余额", "套餐", "账单", "普通商城买家不需要 Workspace"),
        "Legacy tenant mapping": ("旧 `tenant_id` 仅映射 AI `workspace_id`", "buyer_subject_id", "merchant_id", "shop_id", "物理列名可以暂时保留"),
        "Identity derivation": ("不能信任客户端请求体", "已验证的 API Key", "JWT 成员关系", "服务上下文"),
    },
    COMMERCE_MODEL: {
        "Platform checkout": ("跨商家购物车", "Checkout → MerchantOrder → OrderLine", "physical", "AI-credit", "subscription"),
        "Money and refunds": ("仅人民币", "RMB", "不实现税费引擎", "简单运费接口", "订单项和数量级部分退款", "不构成商家资金结算账本", "不实现平台佣金", "商家应收", "结算周期", "提现", "真实分账/打款"),
        "Inventory authority": ("allocation_id", "reservation_id", "Trade", "Go Seckill", "单一写权威", "活动仍开放", "活动结束"),
        "AI fulfillment": ("orderNo:lineNo", "Go Billing", "同一幂等键", "Java 不直接写 Billing 表", "Kafka", "Outbox"),
    },
    STATE_MACHINES: {
        "Transition authority": ("同事务", "Outbox", "Broker Message ID", "不作业务幂等键", "定期对账", "不自动复活终态"),
    },
    AUTHORIZATION_MATRIX: {
        "Identity boundary": ("workspace_id", "buyer_subject_id", "merchant_id", "shop_id", "subject_id", "Keycloak 基础角色", "ShopMember/对象权限分离", "拒绝优先"),
        "Agent confirmation": ("结构化意图", "重查价格、库存、权限、状态和版本", "命令哈希", "用户明确确认", "一次性令牌", "主体、对象、命令哈希、版本和期限", "幂等键", "AI 无权直接批准退款、改价或商家审批", "Langfuse", "不直接读写商城表"),
    },
}
ASSET_COLUMNS = (
    "current_path", "classification", "target_path", "move_trigger",
    "compatibility_updates", "verification_command",
)
EXISTING_ASSETS = (
    "pkg/observability", "pkg/metrics", "pkg/trace", "pkg/kafka", "pkg/importguard",
    "services/agent", "services/billing/internal/outbox", "services/billing/internal/consumer",
    "deploy/langfuse", "eval/ai-gateway",
    "pkg/proto/billing/v1",
)
# A move that has already run leaves its source path gone. The matrix keeps the
# row (it records the move), and the target must exist in its place.
MOVED_ASSETS = {"proto/mall/v1": "contracts/proto/commerce", "services/mall-gen": "gen/go"}
MOVE_UPDATES = ("CI", "Docker", "go:embed", "Buf", "Import Guard", "scripts", "documentation links")
MOVE_PROOF_CASES = (
    ("Move Principles", "separate-behavior", ("路径移动与行为修改分开", "独立变更")),
    ("Move Principles", "regenerate-only", ("生成代码只由源契约再生成", "禁止手改")),
    ("Move Principles", "java-acceptance-first", ("旧 Go 商城只有 Java 验收通过后才移动", "切流", "单一写权威")),
    ("Per-move Updates", "CI", ("CI", "工作目录", "路径过滤", "退出码")),
    ("Per-move Updates", "Docker", ("Docker", "Context", "COPY", "退出码")),
    ("Per-move Updates", "go:embed", ("go:embed", "Vite", "dist", "旧 URL")),
    ("Per-move Updates", "Buf", ("Buf", "源契约", "生成配置", "Go/Java", "兼容")),
    ("Per-move Updates", "Import Guard", ("Import Guard", "旧/新路径", "扫描根", "哨兵")),
    ("Per-move Updates", "scripts", ("scripts", "入口", "相对路径", "退出码")),
    ("Per-move Updates", "documentation links", ("documentation links", "链接", "冻结证据", "不重写")),
    ("Verification Evidence", "command-results", ("精确命令", "退出码", "未运行", "未验证原因", "SHA")),
)
R4_GATE_SECTIONS = (
    "Broker healthy", "Business traffic switched",
    "秒杀 Producer/Consumer 源码与运行证据", "旧 Kafka 入场冻结和排空边界",
    "Pending/Outbox 运输版本", "ACK/不 ACK 重投", "Delay",
    "普通订单/充值/月卡履约", "报价与支付截止", "库存来源与销售模式",
    "对账和恢复", "回退入口", "真实命令、退出码和未验证项", "冻结 Manifest",
)
R4_MANIFEST_FIELDS = (
    "git_sha", "schema_sha256", "proto_sha256", "go_sum_sha256",
    "docker_image_digests", "kafka_topics", "rocketmq_topics", "consumer_groups",
    "test_commands", "test_results", "known_limits", "rollback_entrypoints",
)

# Independent acceptance fixtures: requirements must stay in their own section
# and checklist item; generic content or words in another section do not count.
R4_PROOF_CASES = (
    ("秒杀 Producer/Consumer 源码与运行证据", "source-metadata", "源码证据记录", ("相对路径", "符号", "行范围", "文件摘要", "候选 SHA")),
    ("秒杀 Producer/Consumer 源码与运行证据", "source-call-chain", "源码证据记录", ("Producer", "Publish", "Consumer", "Receive", "Handler", "Reserve")),
    ("秒杀 Producer/Consumer 源码与运行证据", "runtime-pause-resume", "实际调用商品 API", ("暂停 Consumer", "queued/pending", "恢复 Consumer", "voucher/event ID", "ticket/create intent", "订单权威落库")),
    ("秒杀 Producer/Consumer 源码与运行证据", "negative-single-transport", "开关只选择唯一", ("唯一运输路径", "失败关闭", "没有双发", "盲目 Release", "不确定")),
    ("秒杀 Producer/Consumer 源码与运行证据", "negative-policy-not-ready", "新报价策略尚未", ("Reserve 前冻结", "not-ready", "不能调用旧建单/15 分钟")),
    ("Business traffic switched", "runtime-seckill-command", "证明 API 真实入场", ("RocketMQ Producer", "独立 Consumer", "SQL ticket/create intent", "订单权威 RPC", "不", "policy1")),
    ("Business traffic switched", "runtime-order-command", "证明普通订单付款", ("事务任务/outbox", "RocketMQ", "独立 worker", "受保护 RPC", "SQL 终态")),
    ("Business traffic switched", "source-effective-config", "源码开关解析", ("源码开关解析", "启动布局校验", "生产进程有效配置", "实际路由", "本 run")),
    ("旧 Kafka 入场冻结和排空边界", "legacy-partition-drain", "明确 drain-then-switch", ("冻结旧 Producer", "partition", "offset", "committed offset", "lag=0", "原始读取命令")),
    ("旧 Kafka 入场冻结和排空边界", "legacy-pending-intents", "对应商品旧 pending", ("pending=0", "建单/回补/补偿意图=0", "发送结果未知", "阻断")),
    ("Pending/Outbox 运输版本", "transport-policy-raw", "Redis pending", ("不可变原文", "transport_version", "policy_version", "legacy Kafka", "部分/未知版本拒绝")),
    ("ACK/不 ACK 重投", "ack-after-durable-commit", "业务事务/幂等结果", ("耐久隔离原文提交成功后才 ACK", "普通依赖故障不 ACK", "逐条分流")),
    ("ACK/不 ACK 重投", "ack-negative-redelivery", "故意不 ACK→", ("invisible", "同消息重投", "业务幂等", "实际观察记录")),
    ("ACK/不 ACK 重投", "runtime-run-ack-proof", "运行证据保存本 run", ("发布前日志 byte offset", "broker ID", "独立 worker", "ACK confirmed", "不能证明 ACK")),
    ("Delay", "delay-window-routing", "NORMAL/DELAY 类型", ("24 小时", "留 SQL", "NORMAL 唤醒", "原截止/原文不变")),
    ("Delay", "runtime-delay-negative", "真实 DELAY 记录", ("投递时刻", "最早 Receive", "提前/迟到/重复/乱序", "停机", "重新读取 SQL")),
    ("普通订单/充值/月卡履约", "runtime-fulfillment-command", "普通订单实物", ("充值 credit", "月卡 subscription", "独立 worker", "token RPC", "Store→终态")),
    ("普通订单/充值/月卡履约", "negative-worker-authority", "MQ 模式 API", ("旧执行 loop 互斥", "不直接写 SQL", "错 aggregate", "无副作用", "不假 ACK")),
    ("报价与支付截止", "quote-negative-boundaries", "D-1/D/D+30min", ("D+30min", "排队跨 D", "锁交错", "终态零改价", "不重扣库存")),
    ("库存来源与销售模式", "inventory-negative-census", "停止入场、未占预算", ("bounded census", "pending→ticket", "recovery_blocked", "不能部分扫描", "End 删除 live keys")),
    ("对账和恢复", "recovery-negative-requeue", "失败列表按 kind", ("原文", "幂等锚", "generation/终态", "审计", "不能编辑", "不自动复活")),
    ("回退入口", "rollback-negative-env-only", "仅改环境变量", ("Kafka 不安全", "fail-closed", "不能把新策略降", "停流修复")),
    ("真实命令、退出码和未验证项", "command-exit-unverified", "每次运行记录", ("精确命令", "源码 SHA", "退出码", "未运行用 null", "原始证据路径/hash", "未验证原因")),
)


def section_body(text, title):
    start = text.index("## " + title + "\n") + len("## " + title + "\n")
    end = text.find("\n## ", start)
    return text[start:len(text) if end < 0 else end]


def write_doc(tmp_path, text, name="plan.md"):
    path = tmp_path / name
    path.write_text(text, encoding="utf-8")
    return path


def valid_doc(extra=""):
    return (
        "# Preparation\n\n"
        "> 状态：草案\n\n"
        "## Global Constraints\n\n- No product changes.\n\n"
        "## Review Focus\n\n- No invented R4 bindings.\n\n" + extra
    )


def run_make_document_validation():
    """Inspect the real target, execute its document command, avoid suite recursion.

    The outer `make verify-platform-plans` runs both suites. These five existing
    aggregation tests still execute all document checks but must not invoke the
    outer test-running target recursively. No target bypass switch is introduced.
    """
    import shlex
    recipe = subprocess.run(["make", "-n", "verify-platform-plans"], cwd=ROOT, capture_output=True, text=True)
    if recipe.returncode:
        return recipe
    commands = [line for line in recipe.stdout.splitlines()
                if line.startswith("python3 tools/verify/platform_plan_docs.py ")]
    if len(commands) != 1:
        raise AssertionError("Make target must retain exactly one document validation invocation")
    result = subprocess.run(shlex.split(commands[0]), cwd=ROOT, capture_output=True, text=True)
    # Match make's command echo, preserving existing path-coverage assertions.
    return subprocess.CompletedProcess(result.args, result.returncode,
                                       commands[0] + "\n" + result.stdout, result.stderr)


class PlatformPlanDocsTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.tmp_path = Path(temporary.name)

    def errors(self, text):
        return validate_documents([write_doc(self.tmp_path, text)])

    def assert_domain_rules(self, document):
        self.assertTrue(document.is_file(), f"domain specification missing: {document}")
        text = document.read_text(encoding="utf-8")
        self.assertEqual(validate_documents([document]), [])
        for title, tokens in DOMAIN_RULES[document].items():
            body = section_body(text, title)
            for token in tokens:
                with self.subTest(document=document.name, section=title, token=token):
                    self.assertIn(token, body)
                    mutation = text.replace(body, body.replace(token, "removed"), 1)
                    mutation += "\n## Appendix\n" + body
                    path = write_doc(self.tmp_path, mutation, document.name)
                    self.assertTrue(any(title in error for error in validate_documents([path])))
            for replacement in ("\nTODO\n", "\n```markdown\n" + body + "\n```\n",
                                "\n<!--\n" + body + "\n-->\n"):
                with self.subTest(document=document.name, section=title, replacement=replacement):
                    path = write_doc(self.tmp_path, text.replace(body, replacement, 1), document.name)
                    self.assertTrue(any(title in error for error in validate_documents([path])))

    def test_identity_model_forbids_generic_tenant_owner(self):
        self.assert_domain_rules(IDENTITY_MODEL)
        text = IDENTITY_MODEL.read_text(encoding="utf-8")
        body = section_body(text, "Stable identifiers")
        for identifier in STABLE_IDENTIFIERS:
            row = next(line for line in body.splitlines() if line.startswith(f"| `{identifier}` |"))
            self.assertGreaterEqual(len(row.split("|")), 5, "identifier needs meaning and authority")
            for replacement in ("", "<!-- " + row + " -->"):
                path = write_doc(self.tmp_path, text.replace(row, replacement, 1), IDENTITY_MODEL.name)
                self.assertTrue(any(identifier in error for error in validate_documents([path])))

    def test_commerce_model_requires_platform_checkout_split(self):
        self.assert_domain_rules(COMMERCE_MODEL)

    def test_state_machines_cover_coupon_refund_and_review(self):
        self.assert_domain_rules(STATE_MACHINES)
        text = STATE_MACHINES.read_text(encoding="utf-8")
        for machine in MACHINES:
            body = section_body(text, machine)
            for column in TRANSITION_COLUMNS:
                self.assertIn(column, body)
                path = write_doc(self.tmp_path, text.replace(body, body.replace(column, "removed", 1), 1), STATE_MACHINES.name)
                with self.subTest(machine=machine, column=column):
                    self.assertTrue(any(machine in error for error in validate_documents([path])))
            rows = [line for line in body.splitlines() if line.startswith("| `")]
            self.assertGreaterEqual(len(rows), 2)
            self.assertTrue(any("| YES |" in row for row in rows), f"{machine} needs terminal transition")
            for row in rows:
                cells = re.split(r"(?<!\\)\|", row)[1:-1]
                self.assertEqual(len(cells), len(TRANSITION_COLUMNS))
                self.assertTrue(all(cell.strip() for cell in cells))
                for position in range(len(cells)):
                    changed = cells.copy()
                    changed[position] = " "
                    path = write_doc(self.tmp_path, text.replace(row, "|" + "|".join(changed) + "|", 1), STATE_MACHINES.name)
                    with self.subTest(machine=machine, row=row, position=position):
                        self.assertTrue(any(machine in error for error in validate_documents([path])))
            for replacement in ("\nTODO\n", "\n```markdown\n" + body + "\n```\n", "\n<!--\n" + body + "\n-->\n"):
                path = write_doc(self.tmp_path, text.replace(body, replacement, 1), STATE_MACHINES.name)
                self.assertTrue(any(machine in error for error in validate_documents([path])))
        for token in ("refund_id", "item/quantity", "补券", "已购", "参与者"):
            self.assertIn(token, text)

    def test_domain_transition_requirements_are_local(self):
        text = STATE_MACHINES.read_text(encoding="utf-8")
        for machine, commands in REQUIRED_MACHINE_COMMANDS.items():
            body = section_body(text, machine)
            for command in commands:
                matching = [line for line in body.splitlines() if f"| {command} |" in line]
                self.assertTrue(matching, f"{machine}: missing required transition {command}")
                row = matching[0]
                mutation = text.replace(row, "", 1) + "\n## Appendix\n" + row + "\n"
                path = write_doc(self.tmp_path, mutation, STATE_MACHINES.name)
                with self.subTest(machine=machine, command=command):
                    self.assertTrue(any(machine in error and command in error
                                        for error in validate_documents([path])))
            terminal_rows = [line for line in body.splitlines() if "| YES |" in line]
            changed = body
            for row in terminal_rows:
                changed = changed.replace(row, row.replace("| YES |", "| NO |"), 1)
            path = write_doc(self.tmp_path, text.replace(body, changed, 1), STATE_MACHINES.name)
            self.assertTrue(any(machine in error and "terminal" in error for error in validate_documents([path])))

    def test_authorization_ignores_body_identity_fields(self):
        self.assert_domain_rules(AUTHORIZATION_MATRIX)
        text = AUTHORIZATION_MATRIX.read_text(encoding="utf-8")
        body = section_body(text, "Authorization matrix")
        for column in AUTH_COLUMNS:
            header = "| " + " | ".join(AUTH_COLUMNS) + " |"
            path = write_doc(self.tmp_path, text.replace(header, header.replace(column, "removed", 1), 1), AUTHORIZATION_MATRIX.name)
            self.assertTrue(any("Authorization matrix" in error for error in validate_documents([path])))
        for role in DOMAIN_ROLES:
            rows = [line for line in body.splitlines() if line.startswith(f"| {role} |")]
            self.assertTrue(rows, f"role missing: {role}")
            for row in rows:
                cells = re.split(r"(?<!\\)\|", row)[1:-1]
                self.assertEqual(len(cells), len(AUTH_COLUMNS))
                self.assertTrue(all(cell.strip() for cell in cells))
                changed = cells.copy()
                changed[3] = " "
                path = write_doc(self.tmp_path, text.replace(row, "|" + "|".join(changed) + "|", 1), AUTHORIZATION_MATRIX.name)
                self.assertTrue(any("Authoritative query source" in error for error in validate_documents([path])))
            mutation = text.replace(body, "\n".join(line for line in body.splitlines() if line not in rows), 1)
            mutation += "\n## Appendix\n" + "\n".join(rows)
            path = write_doc(self.tmp_path, mutation, AUTHORIZATION_MATRIX.name)
            self.assertTrue(any(role in error for error in validate_documents([path])))

    def assert_semantic_mutation_rejected(self, document, original, replacement, diagnostic):
        text = document.read_text(encoding="utf-8")
        self.assertIn(original, text, "semantic fixture must actually mutate the specification")
        path = write_doc(self.tmp_path, text.replace(original, replacement, 1), document.name)
        self.assertTrue(any(diagnostic in error for error in validate_documents([path])),
                        f"semantic mutation accepted: {replacement}")

    def assert_normative_block_rejected(self, document, original, replacement, diagnostic):
        text = document.read_text(encoding="utf-8")
        self.assertIn(original, first_normative_block(text),
                      "normative fixture must mutate the declared invariant")
        path = write_doc(self.tmp_path, text.replace(original, replacement, 1), document.name)
        self.assertTrue(any(diagnostic in error for error in validate_documents([path])),
                        f"normative mutation accepted: {replacement}")

    def test_normative_block_accepts_compliant_prose_denials(self):
        # A: the two originally reported compliant denials are accepted. Prose
        # is not parsed for polarity, so they cannot trip the gate.
        for document, sentence in (
            (IDENTITY_MODEL, "不允许通用 tenant 所有者。"),
            (AUTHORIZATION_MATRIX, "禁止信任请求体身份字段。"),
        ):
            text = document.read_text(encoding="utf-8")
            mutated = text.replace("## Global Constraints\n",
                                   "## Global Constraints\n\n" + sentence + "\n", 1)
            path = write_doc(self.tmp_path, mutated, document.name)
            with self.subTest(document=document.name, sentence=sentence):
                self.assertEqual(validate_documents([path]), [])

    def test_normative_block_rejects_reversed_invariants(self):
        # B: reversing any design-critical invariant inside the block fails.
        cases = (
            (IDENTITY_MODEL, "subject: tenant-ownership\npolarity: forbid",
             "subject: tenant-ownership\npolarity: require"),
            (COMMERCE_MODEL, "subject: checkout-merchant-splitting\npolarity: require",
             "subject: checkout-merchant-splitting\npolarity: forbid"),
            (STATE_MACHINES, "subject: rocketmq-state-authority\npolarity: forbid",
             "subject: rocketmq-state-authority\npolarity: require"),
            (AUTHORIZATION_MATRIX, "subject: request-body-identity\npolarity: forbid",
             "subject: request-body-identity\npolarity: require"),
        )
        for document, original, replacement in cases:
            with self.subTest(document=document.name, replacement=replacement):
                self.assert_normative_block_rejected(document, original, replacement, "normative block")

    def test_normative_block_rejects_structural_mutations(self):
        # B (structural half): undeclared next state and client-body identity
        # source remain rejected by the retained structural checks.
        text = STATE_MACHINES.read_text(encoding="utf-8")
        row = next(line for line in text.splitlines() if "| ConfirmSuccess |" in line)
        cells = re.split(r"(?<!\\)\|", row)[1:-1]
        cells[5] = " `INVENTED_STATE` "
        path = write_doc(self.tmp_path, text.replace(row, "|" + "|".join(cells) + "|", 1), STATE_MACHINES.name)
        self.assertTrue(any("undeclared state" in error for error in validate_documents([path])))

        auth = AUTHORIZATION_MATRIX.read_text(encoding="utf-8")
        row = next(line for line in section_body(auth, "Authorization matrix").splitlines()
                   if line.startswith("| Customer |"))
        cells = re.split(r"(?<!\\)\|", row)[1:-1]
        cells[3] = " 客户端请求体 buyer_subject_id "
        path = write_doc(self.tmp_path, auth.replace(row, "|" + "|".join(cells) + "|", 1), AUTHORIZATION_MATRIX.name)
        self.assertTrue(any("authoritative source" in error for error in validate_documents([path])))

    def test_normative_block_makes_prose_negation_irrelevant(self):
        # C: double negation/revocation prose is rendered irrelevant by
        # construction; the block remains the sole authority.
        cases = (
            (IDENTITY_MODEL, "不得不允许通用 tenant 所有者。"),
            (IDENTITY_MODEL, "不再不允许通用 tenant 所有者。"),
            (AUTHORIZATION_MATRIX, "不得不信任请求体身份字段。"),
            (AUTHORIZATION_MATRIX, "不能不信任请求体身份字段。"),
            (STATE_MACHINES, "不得不以 RocketMQ 为状态权威。"),
        )
        for document, sentence in cases:
            text = document.read_text(encoding="utf-8")
            mutated = text.replace("## Global Constraints\n",
                                   "## Global Constraints\n\n" + sentence + "\n", 1)
            path = write_doc(self.tmp_path, mutated, document.name)
            with self.subTest(document=document.name, sentence=sentence):
                self.assertEqual(validate_documents([path]), [])
                entries = {entry["subject"]: entry for entry in normative_entries(text)}
                for subject in NORMATIVE_DOCUMENT_SUBJECTS[document]:
                    self.assertEqual(entries[subject]["polarity"], NORMATIVE_SUBJECTS[subject])

    def test_normative_block_soft_line_break_cannot_bypass(self):
        # E: soft line breaks in prose cannot bypass because prose is not parsed.
        for document, prose in (
            (IDENTITY_MODEL, "不得\n不允许通用 tenant 所有者。"),
            (AUTHORIZATION_MATRIX, "禁止\n信任请求体身份字段。"),
            (STATE_MACHINES, "不得\n以 RocketMQ 为状态权威。"),
        ):
            text = document.read_text(encoding="utf-8")
            mutated = text.replace("## Global Constraints\n",
                                   "## Global Constraints\n\n" + prose + "\n", 1)
            path = write_doc(self.tmp_path, mutated, document.name)
            with self.subTest(document=document.name, prose=prose):
                self.assertEqual(validate_documents([path]), [])
                for subject in NORMATIVE_DOCUMENT_SUBJECTS[document]:
                    self.assertIn(f"subject: {subject}", text)

    def test_normative_block_enforces_checkout_splitting(self):
        # F: checkout contradictions in prose are out of scope for polarity
        # parsing, but the subject is enforced through the normative block.
        text = COMMERCE_MODEL.read_text(encoding="utf-8")
        for contradiction in ("禁止跨商家结算。", "不允许跨商家拆单。", "不支持跨商家购物。"):
            mutated = text.replace("## Global Constraints\n",
                                   "## Global Constraints\n\n" + contradiction + "\n", 1)
            path = write_doc(self.tmp_path, mutated, COMMERCE_MODEL.name)
            with self.subTest(contradiction=contradiction):
                # Prose is not parsed; the contradiction does not pass silently
                # as a normative declaration because only the block is checked.
                self.assertEqual(validate_documents([path]), [])
                entries = {entry["subject"]: entry for entry in normative_entries(text)}
                self.assertEqual(entries["checkout-merchant-splitting"]["polarity"], "require")
        self.assert_normative_block_rejected(
            COMMERCE_MODEL,
            "subject: checkout-merchant-splitting\npolarity: require",
            "subject: checkout-merchant-splitting\npolarity: forbid",
            "normative block")

    def test_normative_block_is_present_in_each_domain_document(self):
        # D: each document is accepted and carries its required subjects, and
        # all four design-critical subjects are covered across the set.
        covered = {}
        for document in DOMAIN_DOCUMENTS:
            self.assertEqual(validate_documents([document]), [])
            entries = normative_entries(document.read_text(encoding="utf-8"))
            by_subject = {entry["subject"]: entry["polarity"] for entry in entries}
            for subject in NORMATIVE_DOCUMENT_SUBJECTS[document]:
                self.assertIn(subject, by_subject, f"{document.name} missing {subject}")
                self.assertEqual(by_subject[subject], NORMATIVE_SUBJECTS[subject])
                covered[subject] = by_subject[subject]
        self.assertEqual(covered, NORMATIVE_SUBJECTS)

    def test_normative_block_rejects_malformed_unknown_and_ambiguous(self):
        text = IDENTITY_MODEL.read_text(encoding="utf-8")
        block = first_normative_block(text)
        mutations = (
            ("subject: tenant-ownership\npolarity: forbid\nclaim: x", "claim: x", "malformed"),
            ("subject: tenant-ownership\npolarity: forbid\nclaim: x", "subject: tenant-ownership\npolarity: forbid", "malformed"),
            ("subject: tenant-ownership\npolarity: forbid\nclaim: x", "subject: made-up-subject\npolarity: forbid\nclaim: x", "unknown subject"),
            ("subject: tenant-ownership\npolarity: forbid\nclaim: x", "subject: tenant-ownership\npolarity: maybe\nclaim: x", "ambiguous polarity"),
            ("subject: tenant-ownership\npolarity: forbid\nclaim: x", "subject: tenant-ownership\npolarity: require\nclaim: x", "polarity"),
        )
        for original, replacement, diagnostic in mutations:
            mutated_text = text.replace(block, "\n" + replacement + "\n", 1)
            path = write_doc(self.tmp_path, mutated_text, IDENTITY_MODEL.name)
            with self.subTest(diagnostic=diagnostic):
                errors = "\n".join(validate_documents([path]))
                self.assertIn(diagnostic, errors)
                self.assertIn("normative block", errors)

    def test_normative_block_must_not_be_commented_or_nested(self):
        text = IDENTITY_MODEL.read_text(encoding="utf-8")
        block = first_normative_block(text)
        for replacement in ("<!--\n```normative\n" + block + "\n```\n-->",
                            "```markdown\n```normative\n" + block + "\n```\n```"):
            path = write_doc(self.tmp_path, text.replace(block, replacement, 1), IDENTITY_MODEL.name)
            with self.subTest(replacement=replacement[:20]):
                self.assertTrue(any("missing required invariant" in error
                                    for error in validate_documents([path])))

    def test_normative_block_rejects_conflicting_polarity(self):
        text = STATE_MACHINES.read_text(encoding="utf-8")
        block = first_normative_block(text)
        conflict = block + "\n\nsubject: rocketmq-state-authority\npolarity: require\nclaim: RocketMQ 是状态权威。"
        path = write_doc(self.tmp_path, text.replace(block, conflict, 1), STATE_MACHINES.name)
        errors = "\n".join(validate_documents([path]))
        self.assertIn("conflicting polarity", errors)
        self.assertIn("rocketmq-state-authority", errors)

    def test_rocketmq_is_explicitly_non_authoritative(self):
        text = STATE_MACHINES.read_text(encoding="utf-8")
        entries = {entry["subject"]: entry for entry in normative_entries(text)}
        self.assertEqual(entries["rocketmq-state-authority"]["polarity"], "forbid")
        self.assert_normative_block_rejected(
            STATE_MACHINES,
            "subject: rocketmq-state-authority\npolarity: forbid",
            "subject: rocketmq-state-authority\npolarity: require",
            "normative block")

    def test_state_references_and_terminal_flags_are_consistent(self):
        text = STATE_MACHINES.read_text(encoding="utf-8")
        for machine in MACHINES:
            body = section_body(text, machine)
            rows = [line for line in body.splitlines() if line.startswith("| `")]
            for row in rows:
                cells = re.split(r"(?<!\\)\|", row)[1:-1]
                for position in (0, 5):
                    changed = cells.copy()
                    changed[position] = " `INVENTED_STATE` "
                    path = write_doc(self.tmp_path, text.replace(row, "|" + "|".join(changed) + "|", 1), STATE_MACHINES.name)
                    with self.subTest(machine=machine, position=position, command=cells[1]):
                        self.assertTrue(any(machine in error and "undeclared state" in error for error in validate_documents([path])))
                changed = cells.copy()
                changed[6] = " NO " if cells[6].strip() == "YES" else " YES "
                path = write_doc(self.tmp_path, text.replace(row, "|" + "|".join(changed) + "|", 1), STATE_MACHINES.name)
                self.assertTrue(any(machine in error and "terminal consistency" in error for error in validate_documents([path])))
        self.assert_semantic_mutation_rejected(STATE_MACHINES,
            "| `SUCCEEDED` | ReplayCallback", "| `FAILED` | ReplayCallback", "terminal consistency")
        row = next(line for line in text.splitlines() if "| ConfirmSuccess |" in line)
        cells = re.split(r"(?<!\\)\|", row)[1:-1]
        cells[5] = " `SUCCEEDED, PENDING` "
        path = write_doc(self.tmp_path, text.replace(row, "|" + "|".join(cells) + "|", 1), STATE_MACHINES.name)
        self.assertTrue(any("terminal consistency" in error for error in validate_documents([path])))
        # Retention cleanup is not business revival; no other CLOSED transition is allowed.
        self.assert_semantic_mutation_rejected(STATE_MACHINES,
            "| `PURGED` | YES |", "| `ACTIVE` | NO |", "terminal consistency")

    def test_authority_sources_reject_client_supplied_identity(self):
        text = AUTHORIZATION_MATRIX.read_text(encoding="utf-8")
        rows = [line for line in section_body(text, "Authorization matrix").splitlines()
                if line.startswith("| ") and not line.startswith("| Role |")]
        for row in rows:
            cells = re.split(r"(?<!\\)\|", row)[1:-1]
            for source in ("客户端请求体 subject_id", "client-body buyer_subject_id", "request body workspace_id",
                           "HTTP Header merchant_id", "URL query shop_id", "LLM 意图 subject_id", "随便一个非空来源"):
                changed = cells.copy()
                changed[3] = " " + source + " "
                path = write_doc(self.tmp_path, text.replace(row, "|" + "|".join(changed) + "|", 1), AUTHORIZATION_MATRIX.name)
                with self.subTest(role=cells[0], source=source):
                    self.assertTrue(any("authoritative source" in error for error in validate_documents([path])))

    def test_ai_group_finalizes_delivered_and_cancelled_units(self):
        text = STATE_MACHINES.read_text(encoding="utf-8")
        body = section_body(text, "Fulfillment")
        rows = [line for line in body.splitlines() if line.startswith("| `")]
        confirmation = next(line for line in rows if "| ConfirmAIDelivery |" in line)
        finalization = [line for line in rows if "| FinalizeAIGroup |" in line]
        self.assertTrue(finalization, "L1 cancelled + L2 delivered must have an aggregate-finalization transition")
        self.assertIn("只确认未取消单位", confirmation)
        self.assertIn("| `EXECUTING` | NO |", confirmation)
        self.assertIn("全部未取消单位已确认交付且取消单位有耐久取消结果", finalization[0])
        self.assertIn("无未决/未知单位", finalization[0])
        self.assertIn("取消单位绝不授予权益", finalization[0])
        self.assertIn("| `DELIVERED` | YES |", finalization[0])
        self.assertIn("L1 取消、L2 已交付", body)
        for original, replacement in (
            ("只确认未取消单位", "确认包括取消单位的全部单位"),
            ("全部未取消单位已确认交付且取消单位有耐久取消结果", "全部单位必须有 Billing 授予结果"),
            ("取消单位绝不授予权益", "取消单位也授予权益以完成组"),
        ):
            self.assert_semantic_mutation_rejected(STATE_MACHINES, original, replacement, "AI group semantics")

    def test_contradictory_charge_refunds_only_anomalous_attempt(self):
        text = STATE_MACHINES.read_text(encoding="utf-8")
        body = section_body(text, "Payment")
        row = next(line for line in body.splitlines() if "| ReconcileContradictorySuccess |" in line)
        self.assertNotIn("无已履约有效支付", row)
        self.assertIn("异常尝试自身未关联有效履约", row)
        self.assertIn("不受其他尝试已成功/已履约影响", row)
        self.assertIn("仅退款该异常尝试的额外扣款", row)
        self.assertIn("不影响有效尝试 B 的支付/履约", row)
        self.assertIn("A=FAILED、B=SUCCEEDED 且已履约", body)
        self.assert_semantic_mutation_rejected(STATE_MACHINES,
            "异常尝试自身未关联有效履约；不受其他尝试已成功/已履约影响",
            "无已履约有效支付", "anomalous payment semantics")

    def test_domain_documents_aggregation_and_cli(self):
        result = run_make_document_validation()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("26 validated", result.stdout)
        for path in DOMAIN_DOCUMENTS:
            self.assertIn(str(path.relative_to(ROOT)), result.stdout)
        # A superficially valid Markdown file with a required name fails closed.
        for document in DOMAIN_DOCUMENTS:
            path = write_doc(self.tmp_path, valid_doc(), document.name)
            result = subprocess.run([sys.executable, str(SCRIPT), str(path)], capture_output=True, text=True)
            with self.subTest(document=document.name):
                self.assertEqual(result.returncode, 1)
                self.assertNotIn("Traceback", result.stderr)
                self.assertIn(str(path), result.stderr)

    def test_asset_matrix_covers_existing_systems(self):
        for current in EXISTING_ASSETS:
            with self.subTest(current_path=current):
                if current in MOVED_ASSETS:
                    # The move ran; the source is gone and the target exists.
                    self.assertFalse((ROOT / current).exists(), f"moved path still present: {current}")
                    self.assertTrue((ROOT / MOVED_ASSETS[current]).is_dir(),
                                    f"move target missing: {MOVED_ASSETS[current]}")
                else:
                    self.assertTrue((ROOT / current).is_dir(), f"required path does not exist: {current}")
        self.assertTrue(ASSET_MATRIX.is_file(), "existing asset matrix does not exist")
        self.assertEqual(validate_documents([ASSET_MATRIX]), [])
        text = ASSET_MATRIX.read_text(encoding="utf-8")
        rows = [line for line in text.splitlines() if line.startswith("| `")]
        parsed = [[cell.strip().strip("`") for cell in re.split(r"(?<!\\)\|", row)[1:-1]]
                  for row in rows]
        current_paths = {cells[0] for cells in parsed}
        for current in EXISTING_ASSETS:
            with self.subTest(current_path=current):
                self.assertIn(current, current_paths)
        for cells in parsed:
            with self.subTest(row=cells):
                self.assertEqual(len(cells), len(ASSET_COLUMNS))
                self.assertTrue(all(cells))
                self.assertIn(cells[1], ("retain", "move", "extract", "extend", "replace", "new"))
                if cells[0] in MOVED_ASSETS:
                    self.assertTrue((ROOT / cells[2]).exists(), f"matrix move target missing: {cells[2]}")
                else:
                    self.assertTrue((ROOT / cells[0]).exists(), f"matrix path does not exist: {cells[0]}")
                if cells[0] in ("eval/ai-gateway", "docs/ai-gateway", "deploy/langfuse"):
                    self.assertEqual(cells[1], "retain")
                    self.assertEqual(cells[2], cells[0])
                if cells[2] != cells[0]:
                    for category in MOVE_UPDATES:
                        self.assertIn(category, cells[4])

    def test_asset_matrix_requires_coverage_in_rows_not_prose_or_examples(self):
        text = ASSET_MATRIX.read_text(encoding="utf-8")
        for current in EXISTING_ASSETS:
            row = next(line for line in text.splitlines() if line.startswith(f"| `{current}` |"))
            for appendix in (row, "```markdown\n" + row + "\n```", "<!--\n" + row + "\n-->"):
                with self.subTest(current_path=current, appendix=appendix):
                    mutated = text.replace(row, "", 1) + "\n\n## Appendix\n" + appendix + "\n"
                    # A bare row without headers/separator is not a matrix row.
                    path = write_doc(self.tmp_path, mutated, ASSET_MATRIX.name)
                    self.assertTrue(any("asset matrix" in error and current in error
                                        for error in validate_documents([path])))

    def test_asset_matrix_requires_all_columns_and_nonempty_values(self):
        text = ASSET_MATRIX.read_text(encoding="utf-8")
        row = next(line for line in text.splitlines() if line.startswith("| `pkg/observability` |"))
        cells = re.split(r"(?<!\\)\|", row)
        for position, column in enumerate(ASSET_COLUMNS, 1):
            with self.subTest(column=column, mutation="header"):
                mutated = text.replace(f"| {column} |", "| unknown_column |", 1)
                path = write_doc(self.tmp_path, mutated, ASSET_MATRIX.name)
                self.assertTrue(any("asset matrix" in error and column in error
                                    for error in validate_documents([path])))
            with self.subTest(column=column, mutation="empty-cell"):
                changed = cells.copy()
                changed[position] = " "
                path = write_doc(self.tmp_path, text.replace(row, "|".join(changed), 1), ASSET_MATRIX.name)
                self.assertTrue(any("asset matrix" in error and column in error
                                    for error in validate_documents([path])))

    def test_asset_matrix_classifications_are_exact(self):
        text = ASSET_MATRIX.read_text(encoding="utf-8")
        row = next(line for line in text.splitlines() if line.startswith("| `pkg/observability` |"))
        cells = re.split(r"(?<!\\)\|", row)
        for classification in ("retain", "move", "extract", "extend", "replace", "new", "保留", "retain/extend", "MOVE"):
            changed = cells.copy()
            changed[2] = f" {classification} "
            path = write_doc(self.tmp_path, text.replace(row, "|".join(changed), 1), ASSET_MATRIX.name)
            errors = validate_documents([path])
            with self.subTest(classification=classification):
                if classification in ("retain", "move", "extract", "extend", "replace", "new"):
                    self.assertEqual(errors, [])
                else:
                    self.assertTrue(any("asset matrix" in error and "classification" in error for error in errors))

    def test_asset_matrix_protects_frozen_evidence_and_langfuse(self):
        text = ASSET_MATRIX.read_text(encoding="utf-8")
        for current in ("eval/ai-gateway", "docs/ai-gateway", "deploy/langfuse"):
            row = next(line for line in text.splitlines() if line.startswith(f"| `{current}` |"))
            cells = re.split(r"(?<!\\)\|", row)
            changed_target = cells.copy()
            changed_target[3] = " `eval` "
            for mutation in (row.replace(" retain ", " move "), "|".join(changed_target)):
                path = write_doc(self.tmp_path, text.replace(row, mutation, 1), ASSET_MATRIX.name)
                with self.subTest(current=current, mutation=mutation):
                    self.assertTrue(any("asset matrix" in error and current in error
                                        for error in validate_documents([path])))

    def test_asset_matrix_checks_real_paths_and_duplicates(self):
        text = ASSET_MATRIX.read_text(encoding="utf-8")
        row = next(line for line in text.splitlines() if line.startswith("| `pkg/observability` |"))
        for mutation, message in ((row + "\n" + row, "duplicate current_path"),
                                  (row + "\n" + row.replace("`pkg/observability`", "`pkg/task3-missing`", 1), "does not exist"),
                                  (row + "\n" + row.replace("`pkg/observability`", "`../outside`", 1), "repository-relative")):
            with self.subTest(message=message):
                path = write_doc(self.tmp_path, text.replace(row, mutation, 1), ASSET_MATRIX.name)
                self.assertTrue(any("asset matrix" in error and message in error for error in validate_documents([path])))

    def test_asset_matrix_requires_java_acceptance_before_each_legacy_move(self):
        text = ASSET_MATRIX.read_text(encoding="utf-8")
        for current in ("services/mall-bff", "services/mall-goods", "services/mall-order"):
            row = next(line for line in text.splitlines() if line.startswith(f"| `{current}` |"))
            for token in ("旧 Go 商城只有 Java 验收通过后才移动", "切流"):
                path = write_doc(self.tmp_path, text.replace(row, row.replace(token, "removed"), 1), ASSET_MATRIX.name)
                with self.subTest(current=current, token=token):
                    self.assertTrue(any("asset matrix" in error and current in error and "Java" in error
                                        for error in validate_documents([path])))

    def test_asset_matrix_protects_evidence_descendants(self):
        text = ASSET_MATRIX.read_text(encoding="utf-8")
        row = next(line for line in text.splitlines() if line.startswith("| `eval/ai-gateway` |"))
        child = row.replace("`eval/ai-gateway`", "`eval/ai-gateway/README.md`").replace(" retain ", " move ")
        path = write_doc(self.tmp_path, text.replace(row, row + "\n" + child, 1), ASSET_MATRIX.name)
        self.assertTrue(any("protected asset" in error and "eval/ai-gateway/README.md" in error
                            for error in validate_documents([path])))

    def test_asset_matrix_requires_per_move_compatibility_updates(self):
        text = ASSET_MATRIX.read_text(encoding="utf-8")
        row = next(line for line in text.splitlines() if line.startswith("| `services/agent` |"))
        cells = re.split(r"(?<!\\)\|", row)
        for category in MOVE_UPDATES:
            changed = cells.copy()
            changed[5] = changed[5].replace(category, "removed")
            path = write_doc(self.tmp_path, text.replace(row, "|".join(changed), 1), ASSET_MATRIX.name)
            with self.subTest(category=category):
                self.assertTrue(any("asset matrix" in error and category in error
                                    for error in validate_documents([path])))

    def test_path_move_checklist_requires_local_principles_and_updates(self):
        self.assertTrue(PATH_MOVE_CHECKLIST.is_file(), "path move checklist does not exist")
        self.assertEqual(validate_documents([PATH_MOVE_CHECKLIST]), [])
        text = PATH_MOVE_CHECKLIST.read_text(encoding="utf-8")
        for section, requirement, tokens in MOVE_PROOF_CASES:
            body = section_body(text, section)
            proof = next(line for line in body.splitlines() if line.startswith("- [ ] ")
                         and all(token in line for token in tokens))
            for token in tokens:
                mutated = text.replace(body, body.replace(proof, proof.replace(token, "removed")), 1)
                mutated += "\n## Appendix\n" + proof + "\n"
                path = write_doc(self.tmp_path, mutated, PATH_MOVE_CHECKLIST.name)
                with self.subTest(section=section, requirement=requirement, token=token):
                    self.assertTrue(any(section in error and requirement in error
                                        for error in validate_documents([path])))
        for section in ("Move Principles", "Per-move Updates", "Verification Evidence"):
            body = section_body(text, section)
            for replacement in ("\n- [ ] TODO\n", "\n```markdown\n" + body + "\n```\n", "\n<!--\n" + body + "\n-->\n"):
                path = write_doc(self.tmp_path, text.replace(body, replacement, 1), PATH_MOVE_CHECKLIST.name)
                with self.subTest(section=section, replacement=replacement):
                    self.assertTrue(any(section in error for error in validate_documents([path])))

    def test_platform_plan_aggregation_includes_asset_documents(self):
        result = run_make_document_validation()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("26 validated", result.stdout)
        self.assertIn(str(ASSET_MATRIX.relative_to(ROOT)), result.stdout)
        self.assertIn(str(PATH_MOVE_CHECKLIST.relative_to(ROOT)), result.stdout)

    def test_r4_gate_requires_command_path_proof(self):
        self.assertTrue(R4_GATE.is_file(), "R4 merge gate checklist does not exist")
        self.assertEqual(validate_documents([R4_GATE]), [])
        text = R4_GATE.read_text(encoding="utf-8")
        for section in R4_GATE_SECTIONS:
            with self.subTest(section=section):
                self.assertIn("## " + section + "\n", text)
        for proof in (
            "seckill.orders", "drain-then-switch", "不双发", "policy_version",
            "transport_version", "partition", "lag=0", "pending=0",
            "业务事务", "耐久隔离", "ACK", "24 小时", "D+30min",
            "generation", "legacy_independent", "原文", "未验证",
            "test_commands", "test_results", "rollback_entrypoints",
            "python3 -m unittest tools.verify.tests.test_platform_plan_docs.",
            "make verify-platform-plans",
        ):
            with self.subTest(proof=proof):
                self.assertIn(proof, text)
        for section, requirement, prefix, tokens in R4_PROOF_CASES:
            with self.subTest(section=section, requirement=requirement):
                body = section_body(text, section)
                proof = next(line for line in body.splitlines()
                             if line.startswith(("- [ ] " + prefix, prefix)))
                for token in tokens:
                    self.assertIn(token, proof)
        self.assertNotIn("mall_seckill_orders_v2", text, "do not freeze a candidate R4 value")
        self.assertTrue(R4_MANIFEST_SCHEMA.is_file())

    def test_r4_gate_rejects_local_proof_requirement_removal(self):
        text = R4_GATE.read_text(encoding="utf-8")
        generic = "- [ ] TODO: ACK，不双发，未验证。"
        for section, requirement, prefix, tokens in R4_PROOF_CASES:
            body = section_body(text, section)
            proof = next(line for line in body.splitlines() if line.startswith(("- [ ] " + prefix, prefix)))
            # Also keep the removed words elsewhere: no document-wide escape.
            for token in tokens:
                changed = body.replace(proof, proof.replace(token, "已删除要求"))
                mutated = text.replace(body, changed, 1) + "\n\n## Mutation appendix\n" + proof + "\n"
                with self.subTest(requirement=requirement, removed=token):
                    path = write_doc(self.tmp_path, mutated, R4_GATE.name)
                    self.assertTrue(any(section in error and requirement in error
                                        for error in validate_documents([path])))
            with self.subTest(requirement=requirement, replaced="whole-item"):
                mutated = text.replace(body, body.replace(proof, generic), 1)
                path = write_doc(self.tmp_path, mutated, R4_GATE.name)
                self.assertTrue(any(section in error and requirement in error
                                    for error in validate_documents([path])))

    def test_r4_gate_rejects_generic_producer_consumer_todo(self):
        text = R4_GATE.read_text(encoding="utf-8")
        section = "秒杀 Producer/Consumer 源码与运行证据"
        body = section_body(text, section)
        path = write_doc(self.tmp_path, text.replace(body, "\n- [ ] TODO: ACK，不双发，未验证。\n"), R4_GATE.name)
        errors = "\n".join(validate_documents([path]))
        for requirement in ("source-metadata", "source-call-chain", "runtime-pause-resume",
                            "negative-single-transport", "negative-policy-not-ready"):
            self.assertIn(requirement, errors)

    def test_manifest_schema_rejects_empty_or_wrong_nested_contracts(self):
        schema = json.loads(R4_MANIFEST_SCHEMA.read_text(encoding="utf-8"))
        slots = [("properties", field, "items") for field in (
            "kafka_topics", "rocketmq_topics", "consumer_groups", "test_commands",
            "known_limits", "rollback_entrypoints", "test_results")]
        slots += [("properties", "docker_image_digests", key)
                  for key in ("propertyNames", "additionalProperties")]
        slots += [("properties", "test_results", "items", "properties", field, "items")
                  for field in ("evidence_paths", "unverified")]
        for slot in slots:
            for replacement in ({}, {"type": "integer"}, {"type": ["string", "null"]}):
                mutated = json.loads(json.dumps(schema))
                node = mutated
                for key in slot[:-1]:
                    node = node[key]
                node[slot[-1]] = replacement
                with self.subTest(slot=slot, replacement=replacement):
                    path = write_doc(self.tmp_path, json.dumps(mutated), R4_MANIFEST_SCHEMA.name)
                    self.assertTrue(any(".".join(slot) in error and "requires type" in error
                                        for error in validate_documents([path])))

    def test_manifest_schema_requires_each_result_field_contract(self):
        schema = json.loads(R4_MANIFEST_SCHEMA.read_text(encoding="utf-8"))
        for field in ("command", "exit_code", "status", "evidence_paths", "unverified"):
            for action in ("remove-both", "remove-required", "empty-rule", "wrong-type"):
                mutated = json.loads(json.dumps(schema))
                record = mutated["properties"]["test_results"]["items"]
                if action in ("remove-both", "remove-required"):
                    record["required"].remove(field)
                if action == "remove-both":
                    record["properties"].pop(field)
                elif action == "empty-rule":
                    record["properties"][field] = {}
                elif action == "wrong-type":
                    record["properties"][field] = {"type": "boolean"}
                with self.subTest(field=field, action=action):
                    path = write_doc(self.tmp_path, json.dumps(mutated), R4_MANIFEST_SCHEMA.name)
                    self.assertTrue(any("test_results.items" in error and field in error
                                        for error in validate_documents([path])))

    def test_r4_gate_rejects_removed_or_empty_proof_sections(self):
        text = R4_GATE.read_text(encoding="utf-8")
        for section in R4_GATE_SECTIONS:
            start = text.index("## " + section + "\n")
            end = text.find("\n## ", start + 1)
            end = len(text) if end < 0 else end + 1
            for replacement in ("", "## " + section + "\n\n"):
                with self.subTest(section=section, replacement=replacement):
                    path = write_doc(self.tmp_path, text[:start] + replacement + text[end:],
                                     R4_GATE.name)
                    self.assertTrue(any(section in error
                                        for error in validate_documents([path])))

    def test_manifest_schema_requires_nonempty_fields_without_prefilling(self):
        schema = json.loads(R4_MANIFEST_SCHEMA.read_text(encoding="utf-8"))
        self.assertEqual(validate_documents([R4_MANIFEST_SCHEMA]), [])
        self.assertEqual(schema["type"], "object")
        self.assertFalse(schema["additionalProperties"])
        self.assertEqual(set(schema["required"]), set(R4_MANIFEST_FIELDS))
        self.assertEqual(set(schema["properties"]), set(R4_MANIFEST_FIELDS))
        for field, rule in schema["properties"].items():
            with self.subTest(field=field):
                kind = rule["type"]
                minimum = {"string": "minLength", "array": "minItems", "object": "minProperties"}[kind]
                self.assertGreaterEqual(rule[minimum], 1)

        def check(node):
            if isinstance(node, dict):
                for key, value in node.items():
                    self.assertNotIn(key, ("default", "examples", "const"))
                    check(value)
                if node.get("type") == "string":
                    self.assertGreaterEqual(node.get("minLength", 0), 1)
                    self.assertIn("pattern", node, "whitespace-only strings must be rejected")
            elif isinstance(node, list):
                for value in node:
                    check(value)
        check(schema)

    def test_manifest_schema_rejects_missing_empty_and_prefilled_contracts(self):
        schema = json.loads(R4_MANIFEST_SCHEMA.read_text(encoding="utf-8"))
        mutations = []
        for field in R4_MANIFEST_FIELDS:
            missing = json.loads(json.dumps(schema))
            missing["required"].remove(field)
            mutations.append(missing)
            empty = json.loads(json.dumps(schema))
            rule = empty["properties"][field]
            minimum = {"string": "minLength", "array": "minItems", "object": "minProperties"}[rule["type"]]
            rule[minimum] = 0
            mutations.append(empty)
        prefilled = json.loads(json.dumps(schema))
        prefilled["properties"]["rocketmq_topics"]["default"] = ["guessed.topic"]
        mutations.append(prefilled)
        blank_member = json.loads(json.dumps(schema))
        blank_member["properties"]["kafka_topics"]["items"].pop("pattern")
        mutations.append(blank_member)
        for mutated in mutations:
            with self.subTest(mutated=mutated):
                path = write_doc(self.tmp_path, json.dumps(mutated), R4_MANIFEST_SCHEMA.name)
                self.assertTrue(validate_documents([path]))
        path = write_doc(self.tmp_path, "{broken", R4_MANIFEST_SCHEMA.name)
        self.assertTrue(validate_documents([path]))

    def test_schema_declarations_require_local_freeze_marker(self):
        for declaration in (
            "Schema: guessed_layout", "R4 Schema: guessed_layout",
            "schema_version: 2", "message_schema: guessed_layout",
            "| Schema | 状态 |\n|---|---|\n| guessed_layout | 草案 |",
        ):
            with self.subTest(declaration=declaration):
                self.assertTrue(any("待冻结绑定" in error
                                    for error in self.errors(valid_doc("待冻结绑定\n" + declaration))))
                marked = declaration.replace("草案", "待冻结绑定") if "|" in declaration else declaration + " — 待冻结绑定"
                self.assertEqual(self.errors(valid_doc(marked)), [])

    def test_r4_gate_checks_each_final_binding_row(self):
        text = R4_GATE.read_text(encoding="utf-8")
        for prefix in ("| 秒杀预留、准备及活动截止 |", "| 订单任务、订单截止与已提交事件 |",
                       "| 保留计费 Kafka 与 legacy 排空 |", "| SQL fresh/"):
            row = next(line for line in text.splitlines() if line.startswith(prefix))
            path = write_doc(self.tmp_path, text.replace(row, row.replace("待冻结绑定", "草案")),
                             R4_GATE.name)
            self.assertTrue(any("待冻结绑定" in error for error in validate_documents([path])))

    def test_manifest_schema_cli_rejects_invalid_json_without_traceback(self):
        for content in ("{broken", "[]", '{"required":[{}],"properties":{}}'):
            with self.subTest(content=content):
                path = write_doc(self.tmp_path, content, R4_MANIFEST_SCHEMA.name)
                result = subprocess.run([sys.executable, str(SCRIPT), str(path)],
                                        capture_output=True, text=True)
                self.assertEqual(result.returncode, 1)
                self.assertNotIn("Traceback", result.stderr)
                self.assertIn(str(path), result.stderr)

    def test_rejects_missing_required_sections(self):
        errors = validate_documents([write_doc(self.tmp_path, "# x")])
        self.assertIn("Global Constraints", "\n".join(errors))
        self.assertIn("Review Focus", "\n".join(errors))

    def test_rejects_forbidden_r4_guesses(self):
        errors = validate_documents([
            write_doc(self.tmp_path, "Topic: seckill.future.guess")
        ])
        self.assertTrue(any("待冻结绑定" in error for error in errors))

    def test_accepts_valid_document_and_approved_preparation_plan(self):
        self.assertEqual(self.errors(valid_doc()), [])
        self.assertEqual(validate_documents([PLAN]), [])

    def test_headings_must_be_real_nonempty_sections(self):
        for text in (
            "# x\nGlobal Constraints\nReview Focus\n状态：草案",
            "# x\n```markdown\n## Global Constraints\nx\n## Review Focus\nx\n```\n状态：草案",
            "# x\n状态：草案\n## Global Constraints\n## Review Focus\n",
        ):
            with self.subTest(text=text):
                self.assertTrue(self.errors(text))

    def test_requires_nonempty_status_field_or_task_checklist(self):
        for status in ("", "> 状态：", "> PLAN STATUS:"):
            with self.subTest(status=status):
                errors = self.errors(valid_doc().replace("> 状态：草案", status))
                self.assertTrue(any("status" in error.lower() for error in errors))
        self.assertEqual(self.errors(valid_doc().replace(
            "> 状态：草案", "- [ ] Prepare contract"
        )), [])
        self.assertEqual(self.errors(valid_doc().replace(
            "> 状态：草案", "> **PLAN STATUS: POST-R4 TEMPLATE — NOT EXECUTABLE YET.**"
        )), [])

    def test_checks_table_headers_and_row_width(self):
        for table in (
            "| Focus case | Task | |\n|---|---|---|\n| concern | Task 1 | command |",
            "| Focus case | Task | Exact test/command |\n|---|---|---|\n| concern | Task 1 |",
            "| Focus case | Task | Exact test/command |\n|---|---|\n",
        ):
            with self.subTest(table=table):
                self.assertTrue(any("table" in error.lower()
                                    for error in self.errors(valid_doc(table))))
        self.assertEqual(self.errors(valid_doc(
            "| Name | Command |\n|---|---|\n| fixture | `a \\| b` |\n"
        )), [])

    def test_ownership_table_requires_specified_columns(self):
        errors = self.errors(valid_doc(
            "## Review Focus Ownership\n\n"
            "| Focus case | Task | Wrong |\n|---|---|---|\n| x | Task 1 | y |\n"
        ))
        self.assertTrue(any("Exact test/command" in error for error in errors))
        errors = self.errors(valid_doc("## Review Focus Ownership\n\nNo table.\n"))
        self.assertTrue(any("table" in error.lower() for error in errors))

    def test_ownership_table_requires_nonempty_rows(self):
        for row in ("", "| concern | | command |\n", "| concern | Task 1 | |\n"):
            with self.subTest(row=row):
                errors = self.errors(valid_doc(
                    "## Review Focus Ownership\n\n"
                    "| Focus case | Task | Exact test/command |\n|---|---|---|\n" + row
                ))
                self.assertTrue(any("ownership" in error.lower() for error in errors))

    def test_plan_ownership_tests_resolve_to_real_definitions(self):
        self.assertEqual(validate_documents([PLAN]), [])
        text = PLAN.read_text(encoding="utf-8")
        bogus = text.replace("test_asset_matrix_covers_existing_systems",
                             "test_no_such_existing_definition", 1)
        self.assertNotEqual(bogus, text)
        errors = "\n".join(validate_documents([write_doc(self.tmp_path, bogus, PLAN.name)]))
        self.assertIn("test_no_such_existing_definition", errors)
        self.assertIn("Exact test/command", errors)

    def test_plan_ownership_selector_class_and_method_resolve(self):
        text = PLAN.read_text(encoding="utf-8")
        selector = ("PlatformAnalyticsSemanticsTest."
                    "test_every_metric_field_is_required_and_nonempty -v")
        self.assertIn(selector, text)
        # A fabricated method on a real class is rejected.
        bad_method = text.replace(selector, "PlatformAnalyticsSemanticsTest.test_no_such_method -v", 1)
        self.assertNotEqual(bad_method, text)
        errors = "\n".join(validate_documents([write_doc(self.tmp_path, bad_method, PLAN.name)]))
        self.assertIn("test_no_such_method", errors)
        # A fabricated class with a real method is rejected.
        bad_class = text.replace(selector, "NoSuchClass.test_every_metric_field_is_required_and_nonempty -v", 1)
        self.assertNotEqual(bad_class, text)
        errors = "\n".join(validate_documents([write_doc(self.tmp_path, bad_class, PLAN.name)]))
        self.assertIn("NoSuchClass", errors)
        # The bare `module.method` form (no class) still resolves.
        bare = valid_doc(
            "## Review Focus Ownership\n\n"
            "| Focus case | Task | Exact test/command |\n|---|---|---|\n"
            "| concern | Task 1 | `test_rejects_missing_required_sections`; "
            "`python3 -m unittest tools.verify.tests.test_platform_plan_docs."
            "test_rejects_missing_required_sections -v` |\n"
        )
        self.assertEqual(validate_documents([write_doc(self.tmp_path, bare, PLAN.name)]), [])

    def test_materialized_status_without_ledger_is_rejected_on_plans(self):
        # W2/W4: a bare status swap is not materialization; the exemption is
        # earned by an actual ledger fence, never asserted in prose alone.
        plans = ROOT / "docs/superpowers/plans"
        names = (
            "2026-12-01-身份契约与Java工程基础.md",
            "2026-12-01-Java商城与交易核心.md",
            "2026-12-01-事件分析AI客服前端与K8s.md",
        )
        template_marker = "> **PLAN STATUS: POST-R4 TEMPLATE — NOT EXECUTABLE YET.**"
        for name in names:
            text = (plans / name).read_text(encoding="utf-8")
            for status in (
                "> PLAN STATUS: POST-R4 MATERIALIZED",
                "> PLAN STATUS: post-r4 materialized",
                "> **PLAN STATUS: POST-R4 MATERIALIZED — DONE**",
            ):
                for extra in ("", "- [x] Step 1"):
                    with self.subTest(name=name, status=status, ticked=bool(extra)):
                        swapped = text.replace(template_marker, status, 1)
                        self.assertNotEqual(swapped, text)
                        if extra:
                            swapped = swapped.replace("- [ ] **Step 1", extra + " **Step 1", 1)
                        errors = validate_documents([write_doc(self.tmp_path, swapped, name)])
                        self.assertTrue(errors, "status swap without ledger must fail")

    def test_prose_template_status_protects_three_plans(self):
        plans = ROOT / "docs/superpowers/plans"
        names = (
            "2026-12-01-身份契约与Java工程基础.md",
            "2026-12-01-Java商城与交易核心.md",
            "2026-12-01-事件分析AI客服前端与K8s.md",
        )
        for name in names:
            text = (plans / name).read_text(encoding="utf-8")
            with self.subTest(name=name):
                self.assertEqual(validate_documents([write_doc(self.tmp_path, text, name)]), [])
                checked = text.replace("- [ ] **Step 1", "- [x] **Step 1", 1)
                self.assertNotEqual(checked, text)
                errors = "\n".join(validate_documents([write_doc(self.tmp_path, checked, name)]))
                self.assertIn("POST-R4 TEMPLATE", errors)
                marker = "> **PLAN STATUS: POST-R4 TEMPLATE — NOT EXECUTABLE YET.**"
                self.assertIn(marker, text)
                deleted = text.replace(marker, "> ", 1)
                errors = "\n".join(validate_documents([write_doc(self.tmp_path, deleted, name)]))
                self.assertIn("PLAN STATUS", errors)

    def test_any_document_with_prose_template_marker_rejects_ticked_work(self):
        # Enforcement follows the marker, not a filename allowlist.
        body = ("> **PLAN STATUS: POST-R4 TEMPLATE — NOT EXECUTABLE YET.**\n\n"
                "## Global Constraints\n\n- deferred\n\n## Review Focus\n\n- deferred\n\n")
        clean = write_doc(self.tmp_path, body + "- [ ] Step 1\n", "other-plan.md")
        self.assertEqual(validate_documents([clean]), [])
        ticked = write_doc(self.tmp_path, body + "- [x] Step 1\n", "other-plan.md")
        self.assertIn("POST-R4 TEMPLATE", "\n".join(validate_documents([ticked])))

    def test_roadmap_defers_contract_shapes_to_review_drafts(self):
        roadmap = ROOT / "docs/superpowers/plans/2026-12-01-AI商城平台演进-roadmap.md"
        text = roadmap.read_text(encoding="utf-8")
        self.assertNotIn('"schema_version": 1', text)
        self.assertNotIn("PrincipalContext\n- subject_id", text)
        for reference in ("docs/contracts/async-envelope.schema.json",
                          "docs/contracts/principal-context.proto.txt"):
            self.assertIn(reference, text)
        self.assertEqual(validate_documents([roadmap]), [])

    def test_plan_allowlist_check_handles_non_ascii_paths(self):
        text = PLAN.read_text(encoding="utf-8")
        self.assertIn("core.quotepath=false", text)
        for path in (
            "tools/verify/post_r4_plan_materializer.py",
            "tools/verify/tests/test_post_r4_plan_materializer.py",
        ):
            self.assertIn(path, text)

    def test_rejects_binding_declarations_in_markdown_yaml_and_json(self):
        for declaration in (
            "Topic: seckill.future.guess",
            "- topic: seckill.future.guess",
            '"rocketmq_topic": "seckill.future.guess",',
            "Consumer Group: seckill.future.group",
            "consumer_group: seckill.future.group",
            "R4 SQL column: guessed_column",
            "R4 field: guessed_field",
            "R4 字段: guessed_field",
            "R4 SQL 列：guessed_column",
            "topic_name: seckill.future.guess",
            "topics: [seckill.future.guess]",
            "R4 Topic: `seckill.future.guess`",
            "```yaml\ntopic: seckill.future.guess\n```",
            "```proto\nstring reservation_id = 7;\n```",
            "```sql\nCREATE TABLE reservations (\n guessed_column BIGINT NOT NULL\n);\n```",
        ):
            with self.subTest(declaration=declaration):
                self.assertTrue(any("待冻结绑定" in error
                                    for error in self.errors(valid_doc(declaration))))

    def test_binding_marker_is_local_not_document_wide(self):
        errors = self.errors(valid_doc(
            "待冻结绑定\n\nTopic: seckill.future.guess\n"
            "Topic: another.guess # 待冻结绑定\n"
        ))
        binding_errors = [error for error in errors if "待冻结绑定" in error]
        self.assertEqual(len(binding_errors), 1)
        self.assertIn("seckill.future.guess", binding_errors[0])

    def test_accepts_marked_binding_and_unnumbered_proto_placeholders(self):
        for declaration in (
            "Topic: seckill.future.guess — 待冻结绑定",
            "Consumer Group: 待冻结绑定",
            "R4 field: guessed_field — 待冻结绑定",
            "```proto\nstring reservation_id = FIELD_NUMBER_AFTER_R4_FREEZE;\n```",
            "```proto\nstring reservation_id = 7; // 待冻结绑定\n```",
            "```sql\n guessed_column BIGINT NOT NULL -- 待冻结绑定\n```",
        ):
            with self.subTest(declaration=declaration):
                self.assertEqual(self.errors(valid_doc(declaration)), [])

    def test_binding_tables_check_each_row(self):
        errors = self.errors(valid_doc(
            "| Topic | 状态 |\n|---|---|\n"
            "| seckill.future.guess | 草案 |\n"
            "| future.marked | 待冻结绑定 |\n"
        ))
        self.assertEqual(len(errors), 1)
        self.assertIn("待冻结绑定", errors[0])

    def test_decorated_r4_declarations_require_local_marker(self):
        for declaration in (
            'R4 `Topic`: seckill.future.guess',
            'R4 "SQL column": guessed_column',
            "R4 'Consumer Group': seckill.future.group",
            '- r4 `topic_name`: seckill.future.guess',
        ):
            with self.subTest(declaration=declaration):
                errors = self.errors(valid_doc("待冻结绑定\n\n" + declaration))
                self.assertTrue(any("待冻结绑定" in error for error in errors))
                self.assertEqual(self.errors(valid_doc(declaration + " — 待冻结绑定")), [])

    def test_json_object_bindings_require_local_marker(self):
        for obj in (
            '{"topic": "seckill.future.guess"}',
            '{"name": "fixture", "topic_name": "seckill.future.guess"}',
            '{"bindings": {"rocketmq_topic": "seckill.future.guess"}}',
        ):
            with self.subTest(obj=obj):
                errors = self.errors(valid_doc("待冻结绑定\n\n```json\n" + obj + "\n```"))
                self.assertTrue(any("待冻结绑定" in error for error in errors))
                marked = obj[:-1] + ', "status": "待冻结绑定"}'
                self.assertEqual(self.errors(valid_doc("```json\n" + marked + "\n```")), [])

    def test_binding_names_are_consistent_in_declarations_and_tables(self):
        for name in ("topic_name", "topics", "Kafka Topic Name", "consumer-group",
                     "R4 字段", "SQL 列", "field_numbers"):
            with self.subTest(name=name):
                declaration = name + ": seckill.future.guess"
                table = f"| {name} | 状态 |\n|---|---|\n| seckill.future.guess | 草案 |\n"
                for text in (declaration, table):
                    self.assertTrue(any("待冻结绑定" in error
                                        for error in self.errors(valid_doc(text))))
                self.assertEqual(self.errors(valid_doc(table.replace("草案", "待冻结绑定"))), [])

    def test_optional_outer_pipe_tables_check_row_width(self):
        errors = self.errors(valid_doc("Name | Status\n--- | ---\nfoo | draft | excess\n"))
        self.assertTrue(any("table row has 3 columns; expected 2" in error for error in errors))
        for table in (
            "Name | Status\n--- | ---\nfoo | draft\n",
            "| Name | Status\n--- | --- |\n| foo | draft |\n",
        ):
            with self.subTest(table=table):
                self.assertEqual(self.errors(valid_doc(table)), [])
        self.assertEqual(self.errors(valid_doc("Ordinary prose with a | character.\n")), [])

    def test_optional_outer_pipe_binding_tables_require_local_marker(self):
        table = "Topic | 状态\n--- | ---\nseckill.future.guess | 草案\n"
        errors = self.errors(valid_doc("待冻结绑定\n\n" + table))
        self.assertTrue(any("待冻结绑定" in error for error in errors))
        self.assertEqual(self.errors(valid_doc(table.replace("草案", "待冻结绑定"))), [])

    def test_optional_outer_pipe_ownership_tables_are_checked(self):
        table = ("## Review Focus Ownership\n\n"
                 "Focus case | Task | Exact test/command\n--- | --- | ---\n"
                 "concern | Task 1 | command\n")
        self.assertEqual(self.errors(valid_doc(table)), [])
        errors = self.errors(valid_doc(table.replace("Task 1", "")))
        self.assertTrue(any("nonempty Task" in error for error in errors))

    def test_does_not_treat_readonly_historical_reference_as_binding(self):
        self.assertEqual(self.errors(valid_doc(
            "旧 Kafka `seckill.orders` 入场冻结和排空边界。\n"
            "R4 最终 Schema/Topic/Proto 均在实际合并 SHA 上冻结。\n"
            "```python\n# Negative test fixture, not a binding declaration.\n"
            'write_doc(tmp_path, "Topic: seckill.future.guess")\n```\n'
        )), [])

    def test_collects_all_errors_and_reports_paths(self):
        first = write_doc(self.tmp_path, "# x", "first.md")
        second = write_doc(self.tmp_path, "Topic: seckill.future.guess", "second.md")
        errors = validate_documents([first, second])
        for path in (first, second):
            self.assertTrue(any(str(path) in error for error in errors))
        self.assertGreaterEqual(len(errors), 5)

    def test_empty_input_and_unreadable_files_fail_closed(self):
        self.assertTrue(validate_documents([]))
        missing = self.tmp_path / "missing.md"
        self.assertTrue(any(str(missing) in error for error in validate_documents([missing])))
        self.assertTrue(validate_documents([self.tmp_path]))
        bad = self.tmp_path / "invalid.md"
        bad.write_bytes(b"\xff")
        self.assertTrue(validate_documents([bad]))

    def test_cli_succeeds_and_fails_with_no_tracebacks(self):
        good = write_doc(self.tmp_path, valid_doc(), "good.md")
        bad = write_doc(self.tmp_path, "# x", "bad.md")
        result = subprocess.run([sys.executable, str(SCRIPT), str(good)],
                                capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("1", result.stdout)
        result = subprocess.run([sys.executable, str(SCRIPT), str(bad), str(good)],
                                capture_output=True, text=True)
        self.assertEqual(result.returncode, 1)
        self.assertIn("Global Constraints", result.stderr)
        self.assertNotIn("Traceback", result.stderr)
        result = subprocess.run([sys.executable, str(SCRIPT)],
                                capture_output=True, text=True)
        self.assertEqual(result.returncode, 2)


CONTRACT_ROOT = ROOT / "docs/contracts"
CONTRACT_NAMES = (
    "README.md", "principal-context.proto.txt", "commerce-boundaries.proto.txt",
    "async-envelope.schema.json", "bindings.kafka.yaml.example", "bindings.rocketmq.yaml.example",
)
CONTRACT_DOCUMENTS = tuple(CONTRACT_ROOT / name for name in CONTRACT_NAMES)
TOOL_PAIRS = ("CartMutation", "ClaimCoupon", "CreateConversationDraft", "RequestAfterSale")


class PlatformContractDraftTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.tmp_path = Path(temporary.name) / "contracts"
        self.tmp_path.mkdir()

    def mutate(self, name, original, replacement, diagnostic):
        text = (CONTRACT_ROOT / name).read_text(encoding="utf-8")
        self.assertIn(original, text, "mutation must change the draft")
        path = write_doc(self.tmp_path, text.replace(original, replacement, 1), name)
        errors = "\n".join(validate_documents([path]))
        self.assertIn(diagnostic, errors)

    def schema_mutation(self, change, diagnostic):
        schema = json.loads((CONTRACT_ROOT / "async-envelope.schema.json").read_text(encoding="utf-8"))
        change(schema)
        path = write_doc(self.tmp_path, json.dumps(schema), "async-envelope.schema.json")
        self.assertIn(diagnostic, "\n".join(validate_documents([path])))

    def test_contract_drafts_exist_and_aggregate(self):
        for path in CONTRACT_DOCUMENTS:
            self.assertTrue(path.is_file(), str(path))
        self.assertEqual(validate_documents(list(CONTRACT_DOCUMENTS)), [])
        result = run_make_document_validation()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("26 validated", result.stdout)
        for path in CONTRACT_DOCUMENTS:
            self.assertIn(str(path.relative_to(ROOT)), result.stdout)

    def test_async_catalog_is_domain_owned_and_locally_populated(self):
        name = "README.md"
        text = (CONTRACT_ROOT / name).read_text(encoding="utf-8")
        body = section_body(text, "Async domain catalog")
        for owner in ("ai/billing", "commerce/trade", "commerce/inventory", "commerce/marketing", "commerce/review", "commerce/messaging"):
            self.assertIn(f"| `{owner}` |", body)
            self.mutate(name, f"| `{owner}` |", "| `kafka` |", "domain owner")
        row = next(line for line in body.splitlines() if "CreateOrderForSeckillReservation" in line)
        self.assertIn("| command |", row)
        self.assertIn("reservation_id", row)
        for index, diagnostic in ((0, "domain owner"), (2, "kind"), (3, "business IDs")):
            cells = re.split(r"(?<!\\)\|", row)[1:-1]
            cells[index] = " "
            self.mutate(name, row, "|" + "|".join(cells) + "|", diagnostic)
        self.mutate(name, row, "", "CreateOrderForSeckillReservation")
        self.mutate(name, "| SeckillReservationAccepted | fact |", "| SeckillReservationAccepted | command |", "kind")

    def test_contracts_never_embed_broker_bindings(self):
        for name in ("README.md", "principal-context.proto.txt", "commerce-boundaries.proto.txt"):
            text = (CONTRACT_ROOT / name).read_text(encoding="utf-8")
            for key in ("topic", "consumer_group", "retention", "partition_key", "tag"):
                for declaration in (f"{key}: guess # 待冻结绑定", f'{{"{key}": "guess", "status": "待冻结绑定"}}'):
                    path = write_doc(self.tmp_path, text + "\n" + declaration + "\n", name)
                    self.assertIn("binding-only", "\n".join(validate_documents([path])))
        self.schema_mutation(lambda s: s["properties"].update({"topic": {"type": "string"}}), "binding-only")

    def test_proto_fields_all_have_deferred_numbers(self):
        for name in ("principal-context.proto.txt", "commerce-boundaries.proto.txt"):
            text = (CONTRACT_ROOT / name).read_text(encoding="utf-8")
            fields = re.findall(r"^\s*(?:optional |repeated )?[\w.]+\s+\w+\s*=\s*([^;]+);", text, re.M)
            self.assertGreater(len(fields), 10)
            self.assertEqual(set(fields), {"FIELD_NUMBER_AFTER_R4_FREEZE"})
            for replacement in ("1", "7 /* 待冻结绑定 */", "OTHER_PLACEHOLDER"):
                self.mutate(name, "FIELD_NUMBER_AFTER_R4_FREEZE;", replacement + ";", "deferred field number")
            self.mutate(name, " = FIELD_NUMBER_AFTER_R4_FREEZE;", ";", "deferred field number")

    def test_principal_and_sync_boundary_coverage(self):
        principal = (CONTRACT_ROOT / "principal-context.proto.txt").read_text(encoding="utf-8")
        for message in ("KeycloakSubject", "ServicePrincipal", "AIWorkspaceContext", "DelegatedUserContext"):
            self.assertIn("message " + message + " {", principal)
            self.mutate("principal-context.proto.txt", "message " + message + " {", "message Removed {", message)
        commerce = (CONTRACT_ROOT / "commerce-boundaries.proto.txt").read_text(encoding="utf-8")
        for rpc in ("AllocateInventoryToSeckill", "ReserveSeckill", "CreateOrderForSeckillReservation", "QueryOrderForReservation", "ReleaseSeckillReservation", "ConfirmCheckout", "FulfillAICredit", "FulfillAISubscription", "QueryAIFulfillment"):
            self.assertIn("rpc " + rpc + "(", commerce)
            self.mutate("commerce-boundaries.proto.txt", "rpc " + rpc + "(", "rpc Removed(", rpc)

    def test_preview_confirm_pairs_match_four_permitted_tools(self):
        name = "commerce-boundaries.proto.txt"
        for tool in TOOL_PAIRS:
            for prefix in ("Preview", "Confirm"):
                rpc = prefix + tool
                self.mutate(name, "rpc " + rpc + "(", "rpc Removed(", rpc)
        text = (CONTRACT_ROOT / name).read_text(encoding="utf-8")
        for message, fields in (("ToolPreview", ("command_hash", "object_version", "expires_at")),
                                ("ConfirmToolRequest", ("confirmation_token", "idempotency_key")),
                                ("ConfirmationTokenResult", ("confirmation_token",))):
            block = re.search(r"message " + message + r" \{[\s\S]*?\n\}", text).group()
            for field in fields:
                changed = block.replace("string " + field + " =", "string removed =", 1)
                self.mutate(name, block, changed, field)

    def test_request_body_identity_is_non_authoritative(self):
        self.mutate("README.md", "subject: request-body-identity\npolarity: forbid", "subject: request-body-identity\npolarity: require", "normative block")
        for name in ("principal-context.proto.txt", "commerce-boundaries.proto.txt"):
            self.mutate(name, "// identity_authority: verified-context-and-domain-relations", "// identity_authority: request-body", "identity authority")

    def test_optional_envelope_context_and_field_classification(self):
        schema = json.loads((CONTRACT_ROOT / "async-envelope.schema.json").read_text(encoding="utf-8"))
        self.assertNotIn("context", schema["required"])
        context = schema["properties"]["context"]
        self.assertEqual(context.get("required", []), [])
        for field, classification in (("subject_id", "personal-pseudonymous"), ("workspace_id", "ai-workspace-reference"), ("session_id", "personal-pseudonymous")):
            self.assertEqual(context["properties"][field]["x-classification"], classification)
            self.schema_mutation(lambda s, f=field: s["properties"]["context"].update({"required": [f]}), "optional context")
            self.schema_mutation(lambda s, f=field: s["properties"]["context"]["properties"][f].pop("x-classification"), "classification")
        self.schema_mutation(lambda s: s["required"].append("context"), "optional context")
        self.schema_mutation(lambda s: s["properties"].update({"user_id": {"type": "string"}}), "identity fields belong in optional context")

    def test_commands_and_facts_require_stable_business_ids(self):
        for field in ("event_id", "business_id", "idempotency_key", "aggregate_id", "aggregate_version", "domain_owner", "kind"):
            self.schema_mutation(lambda s, f=field: s["required"].remove(f), "stable envelope")
        for field in ("event_id", "business_id", "idempotency_key", "aggregate_id"):
            self.schema_mutation(lambda s, f=field: s["properties"][f].update({"minLength": 0}), "nonblank business ID")
        self.schema_mutation(lambda s: s["properties"]["idempotency_key"].update({"x-source": "broker-message-id"}), "business idempotency")
        self.schema_mutation(lambda s: s["properties"]["kind"].update({"enum": ["fact"]}), "command/fact/wakeup")

    def test_async_catalog_binds_after_sale_deadline_wakeup(self):
        readme = (CONTRACT_ROOT / "README.md").read_text(encoding="utf-8")
        self.assertIn("CheckAfterSaleDeadline", readme)
        row = next(line for line in section_body(readme, "Async domain catalog").splitlines()
                   if "CheckAfterSaleDeadline" in line)
        self.assertIn("| wakeup |", row)
        self.assertIn("refund_id", row)
        binding = json.loads((CONTRACT_ROOT / "bindings.rocketmq.yaml.example").read_text(encoding="utf-8"))
        bound = {b["contract"]: b for b in binding["bindings"]}
        self.assertIn("CheckAfterSaleDeadline", bound)
        self.assertEqual(bound["CheckAfterSaleDeadline"]["kind"], "wakeup")
        self.assertIn("refund_id", bound["CheckAfterSaleDeadline"]["business_ids"])
        # Removing the row from either file fails closed.
        path = write_doc(self.tmp_path, readme.replace(row + "\n", "", 1), "README.md")
        self.assertIn("CheckAfterSaleDeadline", "\n".join(validate_documents([path])))
        changed = json.loads(json.dumps(binding))
        changed["bindings"] = [b for b in changed["bindings"] if b["contract"] != "CheckAfterSaleDeadline"]
        path = write_doc(self.tmp_path, json.dumps(changed), "bindings.rocketmq.yaml.example")
        self.assertIn("CheckAfterSaleDeadline", "\n".join(validate_documents([path])))

    def test_bindings_are_marked_and_broker_roles_do_not_mix(self):
        for name, broker, allowed in (("bindings.kafka.yaml.example", "kafka", {"fact", "behavior"}), ("bindings.rocketmq.yaml.example", "rocketmq", {"command", "wakeup"})):
            binding = json.loads((CONTRACT_ROOT / name).read_text(encoding="utf-8"))
            self.assertEqual(binding["broker"], broker)
            self.assertGreater(len(binding["bindings"]), 2)
            for index, row in enumerate(binding["bindings"]):
                self.assertIn(row["kind"], allowed)
                for key in ("topic", "consumer_group", "retention", "partition_key", "tag"):
                    self.assertIn("待冻结绑定", row[key])
                    changed = json.loads(json.dumps(binding))
                    changed["bindings"][index][key] = "guessed-binding"
                    path = write_doc(self.tmp_path, json.dumps(changed), name)
                    errors = "\n".join(validate_documents([path]))
                    self.assertIn(f"bindings[{index}].{key}", errors)
                    self.assertIn("待冻结绑定", errors)
                for key, value, diagnostic in (("kind", "command" if broker == "kafka" else "fact", "broker role"), ("domain_owner", broker, "domain owner"), ("business_ids", ["broker_message_id"], "business IDs")):
                    changed = json.loads(json.dumps(binding))
                    changed["bindings"][index][key] = value
                    path = write_doc(self.tmp_path, json.dumps(changed), name)
                    errors = "\n".join(validate_documents([path]))
                    self.assertIn(f"bindings[{index}]", errors)
                    self.assertIn(diagnostic, errors)

    def test_contract_local_fields_and_rpc_types_cannot_be_bypassed(self):
        self.mutate("principal-context.proto.txt", "string subject_id = FIELD_NUMBER_AFTER_R4_FREEZE;", "string removed = FIELD_NUMBER_AFTER_R4_FREEZE;", "KeycloakSubject.subject_id")
        self.mutate("commerce-boundaries.proto.txt", "rpc PreviewCartMutation(CartMutationIntent)", "rpc PreviewCartMutation(RequestAfterSaleIntent)", "RPC signature")
        self.mutate("commerce-boundaries.proto.txt", "rpc ConfirmRequestAfterSale(ConfirmToolRequest)", "rpc ConfirmRequestAfterSale(RequestAfterSaleIntent)", "RPC signature")
        self.mutate("commerce-boundaries.proto.txt", "string reservation_id = FIELD_NUMBER_AFTER_R4_FREEZE;", "string removed = FIELD_NUMBER_AFTER_R4_FREEZE;", "SeckillReservationResult.reservation_id")
        self.mutate("commerce-boundaries.proto.txt", "string idempotency_key = FIELD_NUMBER_AFTER_R4_FREEZE;", "string removed = FIELD_NUMBER_AFTER_R4_FREEZE;", "CommandGuard.idempotency_key")

    def test_catalog_and_tool_pairs_are_not_satisfied_by_appendix(self):
        text = (CONTRACT_ROOT / "README.md").read_text(encoding="utf-8")
        body = section_body(text, "Async domain catalog")
        row = next(line for line in body.splitlines() if "SeckillReservationAccepted | fact" in line)
        path = write_doc(self.tmp_path, text.replace(row, "", 1) + "\n## Appendix\n" + row, "README.md")
        self.assertIn("SeckillReservationAccepted", "\n".join(validate_documents([path])))
        for replacement in ("\n<!--\n" + body + "\n-->\n", "\n```text\n" + body + "\n```\n"):
            path = write_doc(self.tmp_path, text.replace(body, replacement, 1), "README.md")
            self.assertIn("missing domain contract", "\n".join(validate_documents([path])))
        self.mutate("README.md", "| PreviewCartMutation | ConfirmCartMutation |", "| PreviewCartMutation | ConfirmRequestAfterSale |", "Agent tool pairs")

    def test_envelope_cannot_hide_required_context_or_permit_transport(self):
        for change in (
            lambda s: s.update({"dependentRequired": {"producer": ["context"]}}),
            lambda s: s.update({"allOf": [{"required": ["context"]}]}),
            lambda s: s.update({"$ref": "other.schema.json"}),
            lambda s: s["properties"]["context"].update({"minProperties": 3}),
            lambda s: s["properties"]["context"].update({"additionalProperties": True}),
            lambda s: s["properties"].update({"additionalProperties": True}),
        ):
            self.schema_mutation(change, "envelope")
        self.schema_mutation(lambda s: s["properties"]["context"]["properties"].update({"tenant_id": {"type": "string"}}), "classified fields")
        for field in ("event_id", "business_id", "idempotency_key", "aggregate_id"):
            self.schema_mutation(lambda s, f=field: s["properties"][f].update({"pattern": "^\\s*$"}), "nonblank business ID")
        self.schema_mutation(lambda s: s["properties"]["event_id"].update({"const": "broker-offset"}), "prefill")

    def test_json_duplicate_keys_and_malformed_records_fail_closed(self):
        for name in ("async-envelope.schema.json", "bindings.kafka.yaml.example", "bindings.rocketmq.yaml.example"):
            path = write_doc(self.tmp_path, '{"type":"object", "type":"array"}', name)
            self.assertIn("duplicate key", "\n".join(validate_documents([path])))
        for name in ("bindings.kafka.yaml.example", "bindings.rocketmq.yaml.example"):
            text = (CONTRACT_ROOT / name).read_text(encoding="utf-8")
            for rows in ([], [None], [{}], ["bad"]):
                value = json.loads(text)
                value["bindings"] = rows
                path = write_doc(self.tmp_path, json.dumps(value), name)
                result = subprocess.run([sys.executable, str(SCRIPT), str(path)], capture_output=True, text=True)
                self.assertEqual(result.returncode, 1)
                self.assertNotIn("Traceback", result.stderr)
            value = json.loads(text)
            value["topic"] = "root.guess"
            path = write_doc(self.tmp_path, json.dumps(value), name)
            self.assertIn("closed binding", "\n".join(validate_documents([path])))

    def test_proto_comments_or_malformed_blocks_cannot_supply_contracts(self):
        self.mutate("principal-context.proto.txt", "message KeycloakSubject {", "// message KeycloakSubject {", "KeycloakSubject")
        self.mutate("principal-context.proto.txt", "string issuer = FIELD_NUMBER_AFTER_R4_FREEZE;", "string topic = FIELD_NUMBER_AFTER_R4_FREEZE;", "binding-only")
        name = "commerce-boundaries.proto.txt"
        text = (CONTRACT_ROOT / name).read_text(encoding="utf-8")
        for extra in ("enum Bad { X = 1; }", "string surprise = 1; // 待冻结绑定", "message Bad {", "package frozen.guess;"):
            path = write_doc(self.tmp_path, text + "\n" + extra + "\n", name)
            self.assertTrue(validate_documents([path]))

    def test_contract_normative_blocks_remain_closed_and_cross_document(self):
        text = (CONTRACT_ROOT / "README.md").read_text(encoding="utf-8")
        block = "```normative\n" + first_normative_block(text) + "\n```"
        for replacement in ("<!--\n" + block + "\n-->", "```text\n" + block + "\n```", block[:-3]):
            path = write_doc(self.tmp_path, text.replace(block, replacement, 1), "README.md")
            self.assertIn("normative block", "\n".join(validate_documents([path])))
        path = write_doc(self.tmp_path, text.replace("subject: request-body-identity\npolarity: forbid", "subject: request-body-identity\npolarity: require", 1), "README.md")
        self.assertIn("across documents", "\n".join(validate_documents([path, AUTHORIZATION_MATRIX])))

    def test_proto_raw_numeric_assignments_rejected_even_in_comments(self):
        for name in ("principal-context.proto.txt", "commerce-boundaries.proto.txt"):
            text = (CONTRACT_ROOT / name).read_text(encoding="utf-8")
            for extra in ("// string numbered_example = 7;", "/* string numbered_example = 7; */",
                          "/*\n repeated string numbered_example = 7; // 待冻结绑定\n*/",
                          "// string numbered_example =\n// 7;", "// enum Example { VALUE = 7; }",
                          "// string numbered_example = 7 // sample number;", "/* VALUE = 7 */"):
                with self.subTest(name=name, extra=extra):
                    path = write_doc(self.tmp_path, text + "\n" + extra + "\n", name)
                    self.assertIn("WARNING: comment assignment", "\n".join(validate_documents([path])))
            path = write_doc(self.tmp_path, text + "\n// string example = FIELD_NUMBER_AFTER_R4_FREEZE;\n", name)
            self.assertIn("WARNING: comment assignment", "\n".join(validate_documents([path])))

    def test_proto_comment_literals_and_interleaved_assignments_fail_closed(self):
        probes = ("// string numbered_example = 0x7;", "/* string numbered_example = 0x7; */",
                  "// string numbered_example = /* review example */ 7;")
        for name in ("principal-context.proto.txt", "commerce-boundaries.proto.txt"):
            text = (CONTRACT_ROOT / name).read_text(encoding="utf-8")
            for probe in probes:
                with self.subTest(name=name, probe=probe):
                    path = write_doc(self.tmp_path, text + "\n" + probe + "\n", name)
                    errors = "\n".join(validate_documents([path]))
                    self.assertIn("WARNING: comment assignment", errors)
                    self.assertIn(str(path) + ":" + str(len(text.splitlines()) + 2), errors)
            for value in ("7", "0x7", "077", "1e3", "(7)", "arbitrary_identifier", "FIELD_NUMBER_AFTER_R4_FREEZE + 1",
                          "/* review example */ 7", "/* review example */ 0x7"):
                with self.subTest(name=name, value=value):
                    self.mutate(name, " = FIELD_NUMBER_AFTER_R4_FREEZE;", " = " + value + ";", "deferred field number")

    def test_proto_comment_lexer_preserves_placeholders_and_lines(self):
        for name in ("principal-context.proto.txt", "commerce-boundaries.proto.txt"):
            text = (CONTRACT_ROOT / name).read_text(encoding="utf-8")
            self.assertEqual(validate_documents([CONTRACT_ROOT / name]), [])
            for replacement in (" = /* review example */ FIELD_NUMBER_AFTER_R4_FREEZE;",
                                " /* comment */ = FIELD_NUMBER_AFTER_R4_FREEZE;",
                                " = FIELD_NUMBER_AFTER_R4_FREEZE; /* // ignored line delimiter */"):
                path = write_doc(self.tmp_path, text.replace(" = FIELD_NUMBER_AFTER_R4_FREEZE;", replacement, 1), name)
                self.assertEqual(validate_documents([path]), [])
            for original, replacement in (("string issuer", "string /* token separator */ issuer"),
                                          ("repeated string", "repeated /* token separator */ string"),
                                          ("optional ", "optional /* token separator */ ")):
                if original in text:
                    path = write_doc(self.tmp_path, text.replace(original, replacement, 1), name)
                    self.assertEqual(validate_documents([path]), [])
            # A block delimiter inside a line comment is not a block opener.
            path = write_doc(self.tmp_path, text + "\n// not a block comment: /*\n", name)
            self.assertEqual(validate_documents([path]), [])
            # Closing text inside a line comment is not active syntax.
            path = write_doc(self.tmp_path, text + "\n// not an active block closer: */\n", name)
            self.assertEqual(validate_documents([path]), [])
            path = write_doc(self.tmp_path, text + "\n/* unclosed block\n", name)
            self.assertIn("unterminated block comment", "\n".join(validate_documents([path])))
            original = " = FIELD_NUMBER_AFTER_R4_FREEZE;"
            expected_line = text[:text.index(original)].count("\n") + 1
            path = write_doc(self.tmp_path, text.replace(original, " = /* comment */ 0x7;", 1), name)
            self.assertIn(f"{path}:{expected_line}: deferred field number", "\n".join(validate_documents([path])))

    def test_coupon_expiry_and_lock_deadline_ids_are_distinct(self):
        contracts = {"CheckCouponExpiry": ("coupon_instance_id",),
                     "CheckCouponLockDeadline": ("coupon_instance_id", "checkout_id")}
        text = (CONTRACT_ROOT / "README.md").read_text(encoding="utf-8")
        rows = section_body(text, "Async domain catalog").splitlines()
        binding = json.loads((CONTRACT_ROOT / "bindings.rocketmq.yaml.example").read_text(encoding="utf-8"))
        for contract, ids in contracts.items():
            matches = [row for row in rows if f"| {contract} |" in row]
            self.assertEqual(len(matches), 1, contract)
            row = matches[0]
            self.assertIn("| `" + ", ".join(ids) + "` |", row)
            records = [row for row in binding["bindings"] if row["contract"] == contract]
            self.assertEqual(len(records), 1, contract)
            self.assertEqual(records[0]["business_ids"], list(ids))
            bad_ids = ("coupon_instance_id", "checkout_id") if contract == "CheckCouponExpiry" else ("coupon_instance_id",)
            self.mutate("README.md", row, row.replace("`" + ", ".join(ids) + "`", "`" + ", ".join(bad_ids) + "`"), "stable business IDs")
            changed = json.loads(json.dumps(binding))
            index = next(i for i, item in enumerate(changed["bindings"]) if item["contract"] == contract)
            changed["bindings"][index]["business_ids"] = list(bad_ids)
            path = write_doc(self.tmp_path, json.dumps(changed), "bindings.rocketmq.yaml.example")
            self.assertIn(f"bindings[{index}]: stable business IDs", "\n".join(validate_documents([path])))
        self.assertNotIn("| CheckCouponDeadline |", text)
        self.assertEqual(validate_documents([CONTRACT_ROOT / "README.md", CONTRACT_ROOT / "bindings.rocketmq.yaml.example"]), [])

    def test_proto_critical_reference_types_and_cardinality_are_enforced(self):
        cases = (
            ("principal-context.proto.txt", "DelegatedUserContext", "KeycloakSubject", "subject", ""),
            ("principal-context.proto.txt", "PrincipalContext", "ServicePrincipal", "caller", ""),
            ("principal-context.proto.txt", "PrincipalContext", "DelegatedUserContext", "delegated_user", "optional "),
            ("principal-context.proto.txt", "PrincipalContext", "AIWorkspaceContext", "ai_workspace", "optional "),
            ("commerce-boundaries.proto.txt", "InventoryAllocationRequest", "CommandGuard", "guard", ""),
            ("commerce-boundaries.proto.txt", "SeckillReserveRequest", "CommandGuard", "guard", ""),
            ("commerce-boundaries.proto.txt", "OrderForReservationRequest", "CommandGuard", "guard", ""),
            ("commerce-boundaries.proto.txt", "ReservationReleaseRequest", "CommandGuard", "guard", ""),
            ("commerce-boundaries.proto.txt", "CheckoutConfirmRequest", "CommandGuard", "guard", ""),
            ("commerce-boundaries.proto.txt", "AIFulfillmentRequest", "CommandGuard", "guard", ""),
            ("commerce-boundaries.proto.txt", "AIReversalRequest", "CommandGuard", "guard", ""),
            ("commerce-boundaries.proto.txt", "SeckillReservationResult", "BusinessResult", "result", ""),
            ("commerce-boundaries.proto.txt", "OrderForReservationResult", "BusinessResult", "result", ""),
            ("commerce-boundaries.proto.txt", "CheckoutResult", "BusinessResult", "result", ""),
            ("commerce-boundaries.proto.txt", "CheckoutResult", "CheckoutLineSnapshot", "lines", "repeated "),
        )
        for name, message, kind, field, qualifier in cases:
            text = (CONTRACT_ROOT / name).read_text(encoding="utf-8")
            block = re.search(r"message " + message + r" \{[\s\S]*?\n\}", text).group()
            declaration = qualifier + kind + " " + field + " = FIELD_NUMBER_AFTER_R4_FREEZE;"
            for replacement in (qualifier + "string " + field + " = FIELD_NUMBER_AFTER_R4_FREEZE;",
                                ("optional " if not qualifier else "") + kind + " " + field + " = FIELD_NUMBER_AFTER_R4_FREEZE;",
                                ("repeated " if qualifier != "repeated " else "optional ") + kind + " " + field + " = FIELD_NUMBER_AFTER_R4_FREEZE;"):
                with self.subTest(message=message, replacement=replacement):
                    self.mutate(name, block, block.replace(declaration, replacement, 1), "field signature " + message + "." + field)

    def test_contract_formats_fail_closed_without_tracebacks(self):

        for name in CONTRACT_NAMES:
            for content in ("", "{}", "[]", "{broken"):
                path = write_doc(self.tmp_path, content, name)
                result = subprocess.run([sys.executable, str(SCRIPT), str(path)], capture_output=True, text=True)
                self.assertEqual(result.returncode, 1)
                self.assertNotIn("Traceback", result.stderr)
                self.assertIn(str(path), result.stderr)


ANALYTICS_RELATIVE = (
    "contracts/event-catalog.yaml", "semantics/metrics/v1.yaml",
    "semantics/dimensions/v1.yaml", "semantics/attribution/v1.yaml", "quality/rules.yaml",
)
ANALYTICS_ROOT = ROOT / "analytics"
METRIC_FIELDS = (
    "name", "version", "numerator", "denominator", "dedup_key", "window",
    "attribution_window", "late_event_policy", "filters", "dimensions", "source_events", "owner",
)
FIRST_METRICS = {
    "ai_request_success_rate", "provider_p99_ms", "ai_tokens", "ai_cost_rmb_minor",
    "product_exposure_click_rate", "add_to_cart_rate", "payment_conversion_rate",
    "refund_quantity_rate", "review_rate", "chat_initiated_purchase_rate",
    "coupon_claim_rate", "coupon_redemption_rate", "seckill_success_rate",
    "ai_recommendation_conversion_rate",
}


class PlatformAnalyticsSemanticsTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name) / "analytics"
        for relative in ANALYTICS_RELATIVE:
            path = self.root / relative
            path.parent.mkdir(parents=True, exist_ok=True)
            if (ANALYTICS_ROOT / relative).exists():
                path.write_text((ANALYTICS_ROOT / relative).read_text(encoding="utf-8"), encoding="utf-8")

    def load(self, relative):
        return json.loads((self.root / relative).read_text(encoding="utf-8"))

    def save(self, relative, node):
        path = self.root / relative
        path.write_text(json.dumps(node, ensure_ascii=False), encoding="utf-8")
        return path

    def reject(self, relative, change, diagnostic):
        node = self.load(relative)
        change(node)
        path = self.save(relative, node)
        self.assertIn(diagnostic, "\n".join(validate_documents([path])))
        # Restore the independent fixture for the next mutation.
        path.write_text((ANALYTICS_ROOT / relative).read_text(encoding="utf-8"), encoding="utf-8")

    def test_analytics_documents_exist_validate_and_aggregate(self):
        paths = [ANALYTICS_ROOT / relative for relative in ANALYTICS_RELATIVE]
        self.assertTrue(all(path.is_file() for path in paths))
        self.assertEqual(validate_documents(paths), [])
        result = run_make_document_validation()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("26 validated", result.stdout)
        for path in paths:
            self.assertIn(str(path.relative_to(ROOT)), result.stdout)

    def test_every_metric_field_is_required_and_nonempty(self):
        relative = "semantics/metrics/v1.yaml"
        metrics = self.load(relative)["metrics"]
        self.assertTrue(FIRST_METRICS <= {row["name"] for row in metrics})
        for index, metric in enumerate(metrics):
            self.assertTrue(set(METRIC_FIELDS) <= set(metric))
            for field in METRIC_FIELDS:
                for value in (None, "", [], {}):
                    with self.subTest(metric=metric["name"], field=field, value=value):
                        self.reject(relative, lambda n, i=index, f=field, v=value: n["metrics"][i].update({f: v}), field)
                with self.subTest(metric=metric["name"], field=field, value="missing"):
                    self.reject(relative, lambda n, i=index, f=field: n["metrics"][i].pop(f), field)

    def test_metric_coverage_owner_enums_and_duplicate_names(self):
        relative = "semantics/metrics/v1.yaml"
        for name in FIRST_METRICS:
            self.reject(relative, lambda n, name=name: n.update({"metrics": [m for m in n["metrics"] if m["name"] != name]}), name)
        self.reject(relative, lambda n: n["metrics"][0].update({"owner": "kafka"}), "owner")
        self.reject(relative, lambda n: n["metrics"][0].update({"version": "v99"}), "version")
        self.reject(relative, lambda n: n["metrics"][0]["window"].update({"clock": "processing-time"}), "clock")
        self.reject(relative, lambda n: n["metrics"][0]["late_event_policy"].update({"action": "drop-silently"}), "late_event_policy")
        self.reject(relative, lambda n: n["metrics"].append(n["metrics"][0]), "duplicate name")

    def test_metric_unknown_source_event_dimension_and_attribution(self):
        relative = "semantics/metrics/v1.yaml"
        self.reject(relative, lambda n: n["metrics"][0].update({"source_events": ["MadeUpEvent"]}), "unknown source_event")
        self.reject(relative, lambda n: n["metrics"][0].update({"dimensions": ["tenant_id"]}), "unknown dimension")
        self.reject(relative, lambda n: n["metrics"][0].update({"attribution_window": "made-up"}), "unknown attribution_window")
        self.reject(relative, lambda n: n["metrics"][0].update({"dedup_key": ["broker_message_id"]}), "dedup_key")

    def test_events_require_fields_classification_owner_and_no_transport(self):
        relative = "contracts/event-catalog.yaml"
        events = self.load(relative)["events"]
        self.assertEqual({r["category"] for r in events}, {"ai-fact", "commerce-behavior", "commerce-business-fact", "ai-commerce-cross-domain"})
        for index, event in enumerate(events):
            for field in ("name", "version", "category", "kind", "domain_owner", "producer", "data_classification", "dedup_key", "minimal_fields", "emission"):
                with self.subTest(event=event["name"], field=field):
                    self.reject(relative, lambda n, i=index, f=field: n["events"][i].pop(f), field)
        for field, value, diagnostic in (("category", "other", "category"), ("kind", "command", "kind"),
                                         ("domain_owner", "kafka", "domain_owner"),
                                         ("data_classification", "public-PII", "data_classification"),
                                         ("dedup_key", ["offset"], "dedup_key")):
            self.reject(relative, lambda n, f=field, v=value: n["events"][0].update({f: v}), diagnostic)
        for key in ("topic", "kafka_topic", "consumer_group", "partition_key", "retention", "tag"):
            self.reject(relative, lambda n, key=key: n["events"][0].update({key: "guess — 待冻结绑定"}), "binding-only")
        self.reject(relative, lambda n: n["events"][0]["minimal_fields"].append("payload.email"), "forbidden PII")
        self.reject(relative, lambda n: n["events"][0]["minimal_fields"].append("payload.topic"), "binding-only")
        self.reject(relative, lambda n: n["events"][0].update({"dedup_key": ["payload.missing_id"]}), "dedup_key")
        self.reject(relative, lambda n: n["events"].append(n["events"][0]), "duplicate name")

    def test_envelope_and_domain_transitions_remain_consistent(self):
        relative = "contracts/event-catalog.yaml"
        self.reject(relative, lambda n: n.update({"envelope_required": ["event_id"]}), "envelope")
        self.reject(relative, lambda n: n.update({"envelope_optional_context": ["context.subject_id", "context.tenant_id"]}), "optional context")
        self.reject(relative, lambda n: next(e for e in n["events"] if e["name"] == "PaymentSucceeded").update({"domain_owner": "commerce/marketing"}), "domain_owner")
        self.reject(relative, lambda n: next(e for e in n["events"] if e["name"] == "RefundSucceeded")["emission"].update({"command": "ApproveAfterSale"}), "event-producing transition")
        self.reject(relative, lambda n: next(e for e in n["events"] if e["name"] == "ConversationInitiated")["emission"].update({"next_states": ["DRAFT"]}), "event-producing transition")
        self.reject(relative, lambda n: next(e for e in n["events"] if e["name"] == "CouponReleased")["emission"].update({"command": "ReleaseCoupon"}), "event-producing transition")
        self.reject(relative, lambda n: next(e for e in n["events"] if e["name"] == "ReviewModerated")["emission"].update({"command": "ModerateReview"}), "event-producing transition")
        self.reject(relative, lambda n: next(e for e in n["events"] if e["name"] == "ReviewModerated")["emission"].update({"next_states": ["PUBLISHED"]}), "event-producing transition")
        self.reject(relative, lambda n: next(e for e in n["events"] if e["name"] == "CouponReleased").update({"domain_owner": "commerce/review"}), "domain_owner")
        self.reject(relative, lambda n: n["events"].append({**next(e for e in n["events"] if e["name"] == "ConversationMessageSent"), "name": "UnreviewedEvent"}), "reviewed roles")

    def test_dimensions_require_authority_classification_and_optional_identity(self):
        relative = "semantics/dimensions/v1.yaml"
        dimensions = self.load(relative)["dimensions"]
        for name in ("subject_id", "session_id", "product_id", "merchant_id", "shop_id", "model_id", "provider_id", "workspace_id"):
            self.assertIn(name, {d["name"] for d in dimensions})
            self.reject(relative, lambda n, name=name: n.update({"dimensions": [d for d in n["dimensions"] if d["name"] != name]}), name)
        for field in ("source", "authority", "data_classification", "missing_policy"):
            self.reject(relative, lambda n, f=field: n["dimensions"][0].pop(f), field)
        self.reject(relative, lambda n: n["dimensions"][0].update({"missing_policy": "fabricate-user"}), "missing_policy")
        self.reject(relative, lambda n: n["dimensions"][0].update({"authority": "request-body"}), "authority")

    def test_attribution_has_recommendation_chain_and_bounded_join_rules(self):
        relative = "semantics/attribution/v1.yaml"
        policies = self.load(relative)["policies"]
        recommendation = next(p for p in policies if p["name"] == "ai_recommendation")
        self.assertEqual(recommendation["join_keys"], ["recommendation_id", "actor_key", "product_id", "shop_id"])
        self.assertEqual(recommendation["source_events"], ["AIRecommendationCreated", "ProductExposed", "ProductClicked", "CartAdded", "CheckoutConfirmed", "PaymentSucceeded"])
        for field in ("duration", "join_keys", "selection", "ordering", "missing_policy", "source_events", "credit_grain"):
            self.reject(relative, lambda n, f=field: next(p for p in n["policies"] if p["name"] == "ai_recommendation").pop(f), field)
        self.reject(relative, lambda n: n["policies"][0].update({"duration": "forever"}), "duration")
        self.reject(relative, lambda n: n["policies"][0].update({"source_events": ["unknown"]}), "unknown source_event")
        self.reject(relative, lambda n: next(p for p in n["policies"] if p["name"] == "ai_recommendation").update({"join_keys": ["session_id"]}), "recommendation_id")

    def test_design_assigned_behaviors_and_deadline_wakeup_are_cataloged(self):
        relative = "contracts/event-catalog.yaml"
        events = {e["name"]: e for e in self.load(relative)["events"]}
        exposed = events["ProductExposed"]["minimal_fields"]
        for name in ("PageViewed", "SearchPerformed"):
            with self.subTest(event=name):
                event = events[name]
                self.assertEqual((event["category"], event["kind"], event["domain_owner"]),
                                 ("commerce-behavior", "behavior", "commerce/trade"))
                self.assertIn("behavior-collector", event["producer"])
                for field in ("payload.actor_key", "payload.consent", "payload.bot"):
                    self.assertIn(field, event["minimal_fields"])
                self.assertTrue(set(exposed) & set(event["minimal_fields"]))
                self.reject(relative, lambda n, name=name: n.update(
                    {"events": [e for e in n["events"] if e["name"] != name]}), name)
        # Search/page views must not smuggle broker or PII fields.
        self.reject(relative, lambda n: next(e for e in n["events"] if e["name"] == "SearchPerformed")
                    ["minimal_fields"].append("payload.message_text"), "forbidden PII")
        self.reject(relative, lambda n: next(e for e in n["events"] if e["name"] == "PageViewed")
                    .update({"kind": "fact"}), "kind")

    def test_quality_rules_cover_all_categories_with_real_thresholds(self):
        relative = "quality/rules.yaml"
        rules = self.load(relative)["rules"]
        categories = {"required-ids", "time-skew", "unknown-schema", "duplicate-rate", "forbidden-pii", "late-rate", "source-event-gaps"}
        self.assertEqual({r["category"] for r in rules}, categories)
        for category in categories:
            self.reject(relative, lambda n, c=category: n.update({"rules": [r for r in n["rules"] if r["category"] != c]}), category)
        for index, rule in enumerate(rules):
            for field in ("check", "threshold", "window", "action", "owner", "source_events"):
                self.reject(relative, lambda n, i=index, f=field: n["rules"][i].pop(f), field)
        self.reject(relative, lambda n: n["rules"][0].update({"category": "anything"}), "category")
        self.reject(relative, lambda n: n["rules"][0].update({"threshold": -1}), "threshold")
        self.reject(relative, lambda n: n["rules"][0].update({"action": "ignore"}), "action")
        self.reject(relative, lambda n: n["rules"][0].update({"source_events": ["unknown"]}), "unknown source_event")
        self.reject(relative, lambda n: n.update({"forbidden_fields": []}), "forbidden_fields")

    def test_cross_file_validation_uses_supplied_bundle_not_repository_fallback(self):
        catalog = self.load("contracts/event-catalog.yaml")
        catalog["events"] = [e for e in catalog["events"] if e["name"] != "AIRequestCompleted"]
        path = self.save("contracts/event-catalog.yaml", catalog)
        errors = "\n".join(validate_documents([path, self.root / "semantics/metrics/v1.yaml"]))
        self.assertIn("unknown source_event AIRequestCompleted", errors)
        (self.root / "contracts/event-catalog.yaml").unlink()
        errors = "\n".join(validate_documents([self.root / "semantics/metrics/v1.yaml"]))
        self.assertIn("cannot read", errors)

    def test_analytics_malformed_field_types_fail_closed(self):
        collections = dict(zip(ANALYTICS_RELATIVE, ("events", "metrics", "dimensions", "policies", "rules")))
        for relative, collection in collections.items():
            original = self.load(relative)
            for field in original[collection][0]:
                for value in ([], {}, [None], 7, False):
                    # Empty joins are the explicit valid none contract, not a
                    # malformed value; still assert that case is accepted.
                    if relative == "semantics/attribution/v1.yaml" and field == "join_keys" and value == []:
                        node = json.loads(json.dumps(original))
                        node[collection][0][field] = value
                        self.assertEqual(validate_documents([self.save(relative, node)]), [])
                        continue
                    node = json.loads(json.dumps(original))
                    node[collection][0][field] = value
                    path = self.save(relative, node)
                    with self.subTest(relative=relative, field=field, value=value):
                        errors = validate_documents([path])
                        self.assertTrue(errors, "malformed field must fail closed")
            self.save(relative, original)

    def test_quality_rules_apply_to_every_event_and_dimension_sources_are_safe(self):
        self.reject("quality/rules.yaml", lambda n: n["rules"][0].update({"source_events": ["AIRequestCompleted"]}), "source_events coverage")
        self.reject("semantics/dimensions/v1.yaml", lambda n: n["dimensions"][0].update({"source": ["payload.email"]}), "forbidden PII")
        self.reject("semantics/dimensions/v1.yaml", lambda n: n["dimensions"][0].update({"data_classification": "made-up"}), "data_classification")
        self.reject("contracts/event-catalog.yaml", lambda n: n["events"][0].update({"producer": "browser-direct-kafka"}), "producer")

    def test_metric_and_policy_dedup_keys_belong_to_their_sources(self):
        self.reject("semantics/metrics/v1.yaml", lambda n: n["metrics"][0].update({"dedup_key": ["refund_id"]}), "dedup_key source")
        self.reject("semantics/metrics/v1.yaml", lambda n: n["metrics"][0].update({"dimensions": ["product_id"]}), "dimensions source")

    def test_catalog_cannot_smuggle_ddl_and_single_file_cli_checks_dependencies(self):
        self.reject("contracts/event-catalog.yaml", lambda n: n["notes"].append("CREATE TABLE invented (x Int64) ENGINE=MergeTree"), "semantics-only")
        self.reject("quality/rules.yaml", lambda n: n["rules"][0].update({"threshold": float("nan")}), "threshold")
        path = self.root / "semantics/metrics/v1.yaml"
        result = subprocess.run([sys.executable, str(SCRIPT), str(path)], capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("1 validated", result.stdout)

    def test_central_metric_operands_predicates_and_grains_are_enforced(self):
        relative = "semantics/metrics/v1.yaml"
        self.reject(relative, lambda n: next(m for m in n["metrics"] if m["name"] == "refund_quantity_rate").update({"numerator": "count APPROVED refunds"}), "numerator semantic definition")
        self.reject(relative, lambda n: n["metrics"][0].update({"dedup_key": ["workspace_id"]}), "metric grain dedup_key")
        for metric in self.load(relative)["metrics"]:
            for side in ("numerator", "denominator"):
                for field in ("operation", "operands", "predicates", "grain"):
                    self.reject(relative, lambda n, name=metric["name"], side=side, field=field: next(m for m in n["metrics"] if m["name"] == name)[side].update({field: ["invented"]}), side + " semantic definition")
        self.reject(relative, lambda n: next(m for m in n["metrics"] if m["name"] == "refund_quantity_rate")["numerator"].update({"predicates": ["RefundSucceeded:payload.state==APPROVED"]}), "numerator semantic definition")

    def test_catalog_operands_and_lineage_are_declared_not_manufactured(self):
        relative = "contracts/event-catalog.yaml"
        self.reject(relative, lambda n: next(e for e in n["events"] if e["name"] == "AIUsageSettled").update({"minimal_fields": [f for f in next(e for e in n["events"] if e["name"] == "AIUsageSettled")["minimal_fields"] if f not in ("payload.input_tokens", "payload.output_tokens", "payload.cost_rmb_minor")]}), "source-bound operand")
        self.reject(relative, lambda n: next(e for e in n["events"] if e["name"] == "AIUsageSettled")["emission"].update({"next_states": ["PREDEDUCTED"]}), "source-bound predicate")
        self.reject(relative, lambda n: next(e for e in n["events"] if e["name"] == "CheckoutConfirmed").update({"optional_fields": []}), "source-bound operand")
        self.reject(relative, lambda n: next(e for e in n["events"] if e["name"] == "AIRecommendationCreated")["emission"].update({"evidence": "generic committed event"}), "recommendation propagation evidence")
        self.reject(relative, lambda n: next(e for e in n["events"] if e["name"] == "ProductExposed").update({"optional_fields": []}), "source-bound operand")
        self.reject("semantics/attribution/v1.yaml", lambda n: next(p for p in n["policies"] if p["name"] == "ai_recommendation").update({"credit_grain": "any purchase"}), "credit_grain semantic definition")
        for field, value in (("unit", ["workspace_id"]), ("paid_line_cap", "unlimited"), ("stage_order", "arrival-order"), ("required_chain", ["ProductExposed", "PaymentSucceeded"])):
            self.reject("semantics/attribution/v1.yaml", lambda n, f=field, v=value: next(p for p in n["policies"] if p["name"] == "ai_recommendation")["credit_grain"].update({f: v}), "credit_grain semantic definition")

    def test_payment_late_confirmation_uses_authoritative_association_not_deadline(self):
        policy = next(p for p in self.load("semantics/attribution/v1.yaml")["policies"] if p["name"] == "checkout_payment")
        temporal = policy["credit_grain"]["temporal_rule"]
        self.assertEqual(temporal["business_eligibility"], "trust-valid-checkout-association-no-confirmation-deadline")
        self.assertEqual(temporal["anchor"], "CheckoutConfirmed:occurred_at")
        self.assertEqual(temporal["outcome_time"], "PaymentSucceeded:occurred_at")
        self.assertEqual(temporal["bound"], "attribution-duration-only")
        # D=15 minutes: confirmed at minute 20 after RESULT_UNKNOWN but still
        # validly associated is inside the 7-day analytics window; D is not used.
        from datetime import datetime, timedelta, timezone
        start = datetime(2026, 12, 1, tzinfo=timezone.utc)
        deadline, confirmation = start + timedelta(minutes=15), start + timedelta(minutes=20)
        self.assertGreater(confirmation, deadline)
        self.assertLessEqual(confirmation - start, timedelta(days=7))
        self.assertNotIn("payment_deadline", json.dumps(temporal))
        self.reject("semantics/attribution/v1.yaml", lambda n: next(p for p in n["policies"] if p["name"] == "checkout_payment")["credit_grain"]["temporal_rule"].update({"business_eligibility": "confirmation-before-payment_deadline"}), "temporal_rule")

    def test_coupon_redemption_trusts_committed_eligibility_not_processing_expiry(self):
        policy = next(p for p in self.load("semantics/attribution/v1.yaml")["policies"] if p["name"] == "coupon_claim_redeem")
        temporal = policy["credit_grain"]["temporal_rule"]
        self.assertEqual(temporal["business_eligibility"], "trust-committed-core-redemption-no-processing-expiry")
        self.assertEqual(temporal["outcome_time"], "CouponRedeemed:occurred_at")
        self.assertEqual(temporal["bound"], "attribution-duration-only")
        self.assertNotIn("validity", json.dumps(temporal))
        from datetime import datetime, timedelta, timezone
        claim = datetime(2026, 12, 1, tzinfo=timezone.utc)
        expiry, redemption = claim + timedelta(days=1), claim + timedelta(days=2)
        self.assertGreater(redemption, expiry)  # paid original lock, late worker
        self.assertLessEqual(redemption - claim, timedelta(days=30))
        self.assertEqual(policy["credit_grain"]["required_chain"], ["CouponClaimed", "CouponRedeemed"])
        self.reject("semantics/attribution/v1.yaml", lambda n: next(p for p in n["policies"] if p["name"] == "coupon_claim_redeem")["credit_grain"]["temporal_rule"].update({"business_eligibility": "redemption-before-expiry"}), "temporal_rule")

    def test_nonconversion_matures_without_source_gap_but_missing_reference_alerts(self):
        quality = self.load("quality/rules.yaml")["gap_semantics"]
        self.assertEqual(quality["absent_downstream_action"], "normal-nonconversion-after-maturation")
        self.assertEqual(quality["referenced_record_missing"], "incomplete-and-alert")
        self.assertEqual(quality["producer_watermark_discrepancy"], "incomplete-and-alert")
        self.assertEqual(quality["maturation"], "cohort-end-plus-attribution-duration-plus-late-grace")
        self.reject("quality/rules.yaml", lambda n: n["gap_semantics"].update({"absent_downstream_action": "incomplete-and-alert"}), "gap_semantics")
        self.reject("semantics/attribution/v1.yaml", lambda n: next(p for p in n["policies"] if p["name"] == "ai_recommendation")["credit_grain"].update({"absent_action": "incomplete-and-alert"}), "credit_grain semantic definition")

    def test_none_policy_has_no_chain_or_cross_event_time_requirement(self):
        relative = "semantics/attribution/v1.yaml"
        policy = next(p for p in self.load(relative)["policies"] if p["name"] == "none")
        self.assertEqual(policy["join_keys"], [])
        self.assertEqual(policy["ordering"], "single-source-canonicalization")
        self.assertEqual(policy["credit_grain"]["required_chain"], [])
        self.assertEqual(policy["credit_grain"]["stage_order"], "not-applicable")
        self.assertEqual(policy["credit_grain"]["temporal_rule"], {"bound": "none"})
        self.assertEqual(policy["credit_grain"]["unit"], ["metric-source-business-grain"])
        for field, value in (("required_chain", ["AIRequestCompleted", "ProviderAttemptCompleted", "AIUsageSettled"]),
                             ("stage_order", "nondecreasing-event-time"),
                             ("temporal_rule", {"bound": "none", "anchor": "AIRequestCompleted:occurred_at", "outcome_time": "AIUsageSettled:occurred_at"})):
            self.reject(relative, lambda n, f=field, v=value: next(p for p in n["policies"] if p["name"] == "none")["credit_grain"].update({f: v}), "credit_grain semantic definition")

    def test_standalone_ai_completion_attempt_and_settlement_fixtures(self):
        policy = next(p for p in self.load("semantics/attribution/v1.yaml")["policies"] if p["name"] == "none")
        self.assertEqual(policy["credit_grain"]["required_chain"], [])
        metrics = {m["name"]: m for m in self.load("semantics/metrics/v1.yaml")["metrics"]}
        # Each fixture is complete for its metric without any other source
        # record. Test-only arithmetic, not a production/query evaluator.
        fixtures = (
            ("ai_request_success_rate", "AIRequestCompleted", {"request_id": "r-failed", "outcome": "failure"}),
            ("provider_p99_ms", "ProviderAttemptCompleted", {"request_id": "r-attempt", "provider_attempt_id": "a1", "latency_ms": 12}),
            ("ai_tokens", "AIUsageSettled", {"usage_settlement_id": "s1", "input_tokens": 8, "output_tokens": 3}),
            ("ai_cost_rmb_minor", "AIUsageSettled", {"usage_settlement_id": "s1", "cost_rmb_minor": 2, "currency": "RMB"}),
        )
        for name, event, payload in fixtures:
            with self.subTest(metric=name):
                metric = metrics[name]
                self.assertEqual(metric["source_events"], [event])
                self.assertEqual(metric["attribution_window"], "none")
                for side in ("numerator", "denominator"):
                    for operand in metric[side]["operands"]:
                        source, field = operand.split(":", 1)
                        self.assertEqual(source, event)
                        self.assertIn(field.removeprefix("payload."), payload)
                if name == "ai_request_success_rate":
                    required = metric["numerator"]["predicates"][event + ":payload.outcome"]
                    self.assertEqual((int(payload["outcome"] == required), 1), (0, 1))
                elif name == "provider_p99_ms":
                    self.assertEqual((payload["latency_ms"], 1), (12, 1))
                elif name == "ai_tokens":
                    self.assertEqual(payload["input_tokens"] + payload["output_tokens"], 11)
                else:
                    self.assertEqual(payload["cost_rmb_minor"], 2)

    def test_metric_cohort_anchors_are_source_bound_and_fixed(self):
        relative = "semantics/metrics/v1.yaml"
        for index, metric in enumerate(self.load(relative)["metrics"]):
            with self.subTest(metric=metric["name"]):
                self.assertIn(":", metric["window"]["anchor"])
                self.reject(relative, lambda n, i=index: n["metrics"][i]["window"].update({"anchor": "contradictory processing-time anchor"}), "window cohort anchor")
        self.reject(relative, lambda n: n["metrics"][0]["window"].update({"anchor": "AIRequestCompleted:occurred_at"}), "window cohort anchor")

    def test_analytics_cli_malformed_shapes_and_duplicate_keys_fail_closed(self):
        for relative in ANALYTICS_RELATIVE:
            for content in ("", "{}", "[]", "{broken", '{"format":"x", "format":"y"}'):
                path = self.root / relative
                path.write_text(content, encoding="utf-8")
                result = subprocess.run([sys.executable, str(SCRIPT), str(path)], capture_output=True, text=True)
                self.assertEqual(result.returncode, 1)
                self.assertNotIn("Traceback", result.stderr)
                self.assertIn(str(path), result.stderr)
            node = json.loads((ANALYTICS_ROOT / relative).read_text(encoding="utf-8"))
            collection = {"contracts/event-catalog.yaml": "events", "semantics/metrics/v1.yaml": "metrics", "semantics/dimensions/v1.yaml": "dimensions", "semantics/attribution/v1.yaml": "policies", "quality/rules.yaml": "rules"}[relative]
            for rows in ([None], [{}], ["bad"], []):
                node[collection] = rows
                path = self.save(relative, node)
                result = subprocess.run([sys.executable, str(SCRIPT), str(path)], capture_output=True, text=True)
                self.assertEqual(result.returncode, 1)
                self.assertNotIn("Traceback", result.stderr)


ENGINEERING_DOCS = {
    "java-build-standard.md": ("build", {
        "go_module": "root go.mod retained", "go_work": "forbidden",
        "java": 21, "gradle_roots": 1, "version_catalog": "gradle/libs.versions.toml",
        "deployable_module": "one per deployable", "domain_boundary": "packages + ArchUnit",
        "framework_versions": {name: "post-R4 materialization" for name in ("Spring Boot", "MyBatis", "Flyway", "RocketMQ")},
        "generator_versions": "exact pinned; latest forbidden",
    }),
    "frontend-workspace-standard.md": ("build", {
        "manager": "pnpm workspace", "apps": ["customer-web", "operations-web"],
        "route_ownership": {"shopping": "customer-web", "merchant-management": "operations-web", "platform-management": "operations-web", "ai-operations": "operations-web", "analytics": "operations-web"},
        "shared_packages": ["ui", "api-client", "auth", "telemetry", "test-utils"],
        "shared_root": "packages/web", "duplicate_implementation": "forbidden",
        "generator_versions": "exact pinned; latest forbidden", "embed_removal": "after extraction acceptance",
    }),
    "kustomize-standard.md": ("build", {
        "first_party_authority": "Kustomize only", "helm": "third-party charts only",
        "root": "deploy/kustomize", "layout": ["base", "components", "overlays"],
        "minimum": ["Deployment", "Service", "startupProbe", "readinessProbe", "livenessProbe", "Migration Job"],
        "deployability": "Phase 1", "ha": "Phase 8", "generator_versions": "exact pinned; latest forbidden",
    }),
    "test-pyramid.md": ("testing", {
        "unit": "colocated", "component": "colocated", "Testcontainers": "colocated",
        "top_level_tests": "cross-service system suites only", "eval": "separate; retained",
        "system_suites": ["system", "e2e", "load", "chaos", "compatibility"],
        "skip": "unverified; not PASS", "java_test_stack": ["JUnit 5", "Testcontainers", "ArchUnit"],
    }),
    "post-r4-plan-template.md": ("planning", {
        "first_read": "Freeze Manifest", "base_sha": "manifest.git_sha",
        "manifest_checksum": "raw-byte SHA-256", "r4_owned_digest": "full census digest recomputed from the frozen tree",
        "bindings": ["real files", "signatures", "field numbers", "versions", "test class/method", "Run", "fixtures", "prerequisites", "cleanup"],
        "reject": ["non-ancestor r4_base_sha", "R4-owned hash drift", "placeholders", "RED/GREEN without Run", "Review Focus without owner"],
        "authorization": "no implementation before materialization PASS",
    }),
}


class PlatformEngineeringStandardsTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.tmp = Path(temporary.name)

    def text(self, name):
        directory, _ = ENGINEERING_DOCS[name]
        return (ROOT / "docs/architecture" / directory / name).read_text(encoding="utf-8")

    def save(self, name, text):
        return write_doc(self.tmp, text, name)

    def policy(self, text):
        return json.loads(re.search(r"```engineering\n([\s\S]*?)\n```", text).group(1))

    def replace_policy(self, text, policy):
        return re.sub(r"```engineering\n[\s\S]*?\n```", lambda _: "```engineering\n" + json.dumps(policy, ensure_ascii=False) + "\n```", text, count=1)

    def test_all_five_standards_and_make_aggregation(self):
        paths = []
        for name, (directory, expected) in ENGINEERING_DOCS.items():
            path = ROOT / "docs/architecture" / directory / name
            self.assertTrue(path.is_file(), name)
            text = self.text(name)
            self.assertEqual(self.policy(text), expected)
            self.assertEqual(validate_documents([path]), [])
            paths.append(path)
        result = run_make_document_validation()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("26 validated", result.stdout)
        for path in paths:
            self.assertIn(str(path.relative_to(ROOT)), result.stdout)

    def test_every_policy_field_rejects_missing_wrong_and_extra_values(self):
        for name, (_, expected) in ENGINEERING_DOCS.items():
            text = self.text(name)
            for field in expected:
                for value in (None, "removed", "latest", [], {}):
                    with self.subTest(name=name, field=field, value=value):
                        policy = self.policy(text)
                        policy[field] = value
                        errors = validate_documents([self.save(name, self.replace_policy(text, policy))])
                        self.assertIn(field, "\n".join(errors))
                policy = self.policy(text)
                del policy[field]
                self.assertIn(field, "\n".join(validate_documents([self.save(name, self.replace_policy(text, policy))])))
            policy = self.policy(text)
            policy["shadow_authority"] = "allowed"
            self.assertIn("shadow_authority", "\n".join(validate_documents([self.save(name, self.replace_policy(text, policy))])))

    def test_semantic_counterexamples_are_rejected(self):
        mutations = {
            "java-build-standard.md": {"java": 17, "gradle_roots": 2, "go_work": "required", "domain_boundary": "one Gradle module per domain", "framework_versions": {name: "3.5.0" for name in ("Spring Boot", "MyBatis", "Flyway", "RocketMQ")}},
            "frontend-workspace-standard.md": {"apps": ["customer-web", "operations-web", "analytics-web"], "embed_removal": "before extraction acceptance"},
            "kustomize-standard.md": {"first_party_authority": "Kustomize + Helm", "deployability": "Phase 8"},
            "test-pyramid.md": {"unit": "tests/unit", "component": "tests/component", "Testcontainers": "tests/integration", "eval": "tests/eval", "skip": "PASS"},
            "post-r4-plan-template.md": {"first_read": "old report", "base_sha": "candidate SHA", "reject": ["non-ancestor r4_base_sha"]},
        }
        for name, fields in mutations.items():
            for field, value in fields.items():
                policy = self.policy(self.text(name))
                policy[field] = value
                self.assertIn(field, "\n".join(validate_documents([self.save(name, self.replace_policy(self.text(name), policy))])))

    def test_policy_block_cannot_be_hidden_duplicated_or_malformed(self):
        for name in ENGINEERING_DOCS:
            text = self.text(name)
            block = re.search(r"```engineering\n[\s\S]*?\n```", text).group()
            for replacement in ("", "<!--\n" + block + "\n-->", block + "\n" + block, "```engineering\n{broken\n```", '```engineering\n{"java":21,"java":17}\n```'):
                self.assertTrue(validate_documents([self.save(name, text.replace(block, replacement, 1))]))
            self.assertTrue(validate_documents([self.save(name, valid_doc())]))

    def test_local_engineering_requirements_cannot_move_to_appendix(self):
        sections = {
            "java-build-standard.md": {"Module and package boundaries": ("ArchUnit", "JUnit 5", "Testcontainers"), "Flyway baseline": ("Baseline", "checksum", "失败关闭"), "Generated code": ("Buf", "禁止手改", "latest")},
            "frontend-workspace-standard.md": {"Extraction and embed gate": ("go:embed", "旧 URL", "鉴权", "Vite", "禁止复制")},
            "kustomize-standard.md": {"Minimum deployability": ("Deployment", "Service", "Probe", "Migration Job", "失败关闭")},
            "test-pyramid.md": {"Ownership and evidence": ("契约", "集成", "E2E", "负载", "Chaos", "Eval", "SKIP")},
            "post-r4-plan-template.md": {"Materialization gate": ("git merge-base --is-ancestor", "r4_base_sha", "R4-owned", "...", "corresponding tests", "RED", "GREEN", "Run", "owner")},
        }
        for name, rules in sections.items():
            text = self.text(name)
            for section, tokens in rules.items():
                body = section_body(text, section)
                for token in tokens:
                    self.assertIn(token, body)
                    mutation = text.replace(body, body.replace(token, "removed"), 1) + "\n## Appendix\n" + body
                    self.assertIn(section, "\n".join(validate_documents([self.save(name, mutation)])))
                for replacement in ("\nTODO\n", "\n<!--\n" + body + "\n-->\n", "\n```text\n" + body + "\n```\n"):
                    self.assertIn(section, "\n".join(validate_documents([self.save(name, text.replace(body, replacement, 1))])))

    def test_filled_plan_read_only_gate_accepts_real_bindings(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        root, plan = self.filled_plan()
        before = subprocess.check_output(["git", "status", "--porcelain"], cwd=root)
        self.assertEqual(validate_materialized_plan(plan, root), [])
        self.assertEqual(subprocess.check_output(["git", "status", "--porcelain"], cwd=root), before)

    def test_frontend_route_ownership_is_pinned_independently_of_app_count(self):
        name = "frontend-workspace-standard.md"
        text = self.text(name)
        expected = ENGINEERING_DOCS[name][1]["route_ownership"]
        self.assertEqual(self.policy(text).get("route_ownership"), expected)
        for route, owner in expected.items():
            policy = self.policy(text)
            policy["route_ownership"][route] = "customer-web" if owner == "operations-web" else "operations-web"
            self.assertEqual(policy["apps"], ["customer-web", "operations-web"])
            self.assertIn("route_ownership", "\n".join(validate_documents([self.save(name, self.replace_policy(text, policy))])))

    def test_planned_regression_method_in_existing_suite_materializes(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        import copy
        root, plan = self.filled_plan()
        task = plan["tasks"][0]
        task["files"] = [{"path": "source.txt", "action": "edit"}]
        task["test"] = {"path": "source.txt", "class": "signature", "method": "rejectsDuplicate",
            "symbols": {"class": "existing", "method": "planned"},
            "signature": "void rejectsDuplicate()",
            "assertions": [{"expression": "duplicateResult.status", "expected": "CONFLICT"}]}
        plan["review_focus"][0]["test"] = "signature.rejectsDuplicate"
        for step in task["steps"]:
            step["Run"] = "./gradlew test --tests signature.rejectsDuplicate"
        self.assertEqual(validate_materialized_plan(plan, root), [])
        mutations = [
            (lambda p: p["tasks"][0]["test"].pop("symbols"), "symbols"),
            (lambda p: p["tasks"][0]["test"]["symbols"].update({"method": "existing"}), "method"),
            (lambda p: p["tasks"][0]["test"].pop("signature"), "signature"),
            (lambda p: p["tasks"][0]["test"].update({"signature": "void otherMethod()"}), "signature"),
            (lambda p: p["tasks"][0]["test"].update({"assertions": []}), "assertions"),
            (lambda p: p["tasks"][0]["test"]["assertions"][0].update({"expected": ""}), "assertions"),
            (lambda p: p["tasks"][0]["files"][0].update({"action": "read"}), "edit"),
            (lambda p: p["tasks"][0]["files"][0].update({"action": "create"}), "create"),
            (lambda p: p["tasks"][0]["test"]["symbols"].update({"class": "unknown"}), "symbols"),
            (lambda p: p["tasks"][0]["test"].update({"class": "MissingSuite"}), "class"),
        ]
        for mutation, diagnostic in mutations:
            altered = copy.deepcopy(plan); mutation(altered)
            self.assertIn(diagnostic, "\n".join(validate_materialized_plan(altered, root)))

    def test_placeholder_scan_accepts_java_generics_and_go_recursive_commands(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        import copy
        root, plan = self.filled_plan()
        task = plan["tasks"][0]
        task["signatures"] = ["List<Order> queryOrders(SubjectId subjectId)", "Map<String, List<Order>> groupOrders()"]
        for step in task["steps"]:
            step["Run"] = "go test ./pkg/importguard/... -run rejectsDuplicate -count=1"
        task["steps"].append({"phase": "REFACTOR", "Run": "CGO_ENABLED=0 go build ./...", "expected": "PASS"})
        # Cover the exact requested TestGuard command as a non-RED/GREEN suite.
        task["steps"].append({"phase": "REGRESSION", "Run": "go test ./pkg/importguard/... -run TestGuard -count=1", "expected": "PASS"})
        self.assertEqual(validate_materialized_plan(plan, root), [])
        for value in ("...", "queryOrders(...)", "corresponding tests", "<真实ledger.json路径>", "<test-class>", "List<TBD> queryOrders()", "go test ./... -run <test-name>", "go test ./... && ..."):
            altered = copy.deepcopy(plan); altered["tasks"][0]["signatures"] = [value]
            self.assertIn("placeholder", "\n".join(validate_materialized_plan(altered, root)))

    def test_exact_versions_accept_tool_releases_and_reject_mutable_identifiers(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        import copy
        root, plan = self.filled_plan()
        for tool, versions in {"Gradle": ["8.14", "8.14.1"], "protoc": ["29.3", "30.0"], "Go": ["1.24", "1.24.1"], "Java": ["21", "21.0.8"], "buf": ["v1.36.0"], "Spring Boot": ["3.5.0", "3.5.0-RC1"]}.items():
            for version in versions:
                altered = copy.deepcopy(plan); altered["versions"][tool] = version
                self.assertEqual(validate_materialized_plan(altered, root), [], (tool, version))
        for tool, version in (("buf", "1.36"), ("Spring Boot", "3.5"), ("protoc", "29"), ("Gradle", "8.14-SNAPSHOT"), ("Spring Boot", "1.2.3-SNAPSHOT"), ("buf", "1.2.3-dev"), ("buf", "latest"), ("buf", "1.2.+"), ("buf", "^1.2.3"), ("buf", "[1.2,2.0)"), ("buf", "1.2.3-main"), ("buf", "1.2.3+nightly")):
            altered = copy.deepcopy(plan); altered["versions"][tool] = version
            self.assertIn("versions", "\n".join(validate_materialized_plan(altered, root)), (tool, version))

    def go_subtest_plan(self, existing_suite=False):
        root, plan = self.filled_plan()
        task = plan["tasks"][0]
        declaration = ('func TestGuard(t *testing.T) {\n'
                       '    t.Run("rejectsDuplicate", func(t *testing.T) {\n'
                       '        if duplicateResult.Status != "CONFLICT" { t.Fatal("duplicate accepted") }\n'
                       '    })\n}\n')
        if existing_suite:
            (root / "guard_test.go").write_text("package importguard\nfunc TestExisting(t *testing.T) {}\n")
        task["files"] = [{"path": "guard_test.go", "action": "edit" if existing_suite else "create"}]
        task["test"] = {"path": "guard_test.go", "class": "importguard", "method": "TestGuard/rejectsDuplicate",
                        "symbols": {"class": "existing" if existing_suite else "planned", "method": "planned"},
                        "parent_function": "TestGuard", "subtest_selector": "rejectsDuplicate",
                        "signature": declaration,
                        "assertions": [{"expression": "duplicateResult.Status", "expected": "CONFLICT"}]}
        task["signatures"] = [declaration]
        for step in task["steps"]:
            step["Run"] = "go test ./pkg/importguard -run TestGuard/rejectsDuplicate -count=1"
        plan["review_focus"][0]["test"] = "importguard.TestGuard/rejectsDuplicate"
        return root, plan

    def test_declarative_go_binding_accepts_if_blocks_existing_and_tables(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        import copy
        root, plan = self.go_subtest_plan()
        exact_if = ('func TestGuard(t *testing.T) {\n'
                    '    if true {\n'
                    '        t.Run("rejectsDuplicate", func(t *testing.T) {\n'
                    '            got := "CONFLICT"\n'
                    '            if got != "CONFLICT" { t.Fatalf("got %s, want CONFLICT", got) }\n'
                    '        })\n'
                    '    }\n}\n')
        bodies = [exact_if,
            exact_if.replace("if true", "for i := 0; i < 1; i++"),
            exact_if.replace("if true ", ""),
            'func TestGuard(t *testing.T) { invoke := func() { t.Run("rejectsDuplicate", func(t *testing.T) { t.Fatal("CONFLICT") }) }; invoke() }',
            'func TestGuard(t *testing.T) { cases := []string{"rejectsDuplicate"}; for _, name := range cases { t.Run(name, func(t *testing.T) { t.Fatal("CONFLICT") }) } }',
            'func TestGuard ( t * testing . T ) { t . Run ( "rejectsDuplicate", func (t *testing.T) { t.Fatal("CONFLICT") } ) }']
        for signature in bodies:
            for mode in ("create", "planned-edit", "existing-edit"):
                altered = copy.deepcopy(plan)
                task = altered["tasks"][0]
                task["test"]["signature"] = signature
                path = root / "guard_test.go"
                if path.exists():
                    path.unlink()
                if mode != "create":
                    path.write_text("package importguard\n" + signature)
                    task["files"][0]["action"] = "edit"
                    task["test"]["symbols"]["class"] = "existing"
                    if mode == "existing-edit":
                        task["test"]["symbols"]["method"] = "existing"
                self.assertEqual(validate_materialized_plan(altered, root), [], (signature, mode))

    def test_declarative_go_binding_rejects_absent_literals_parents_and_runs(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        import copy
        root, plan = self.go_subtest_plan()
        mutations = [
            (lambda t: t["test"].pop("parent_function"), "parent_function"),
            (lambda t: t["test"].pop("subtest_selector"), "selector"),
            (lambda t: t["test"].update({"parent_function": "TestOther"}), "parent_function"),
            (lambda t: t["test"].update({"signature": "func TestGuard(t *testing.B) { t.Run(\"rejectsDuplicate\", func(t *testing.T) {}) }"}), "signature"),
            (lambda t: t["test"].update({"signature": "func TestGuard(t *testing.T) { t.Run(\"different\", func(t *testing.T) {}) }"}), "signature"),
            (lambda t: t["steps"][0].update({"Run": "go test ./pkg/importguard -run TestGuard/other -count=1 # TestGuard/rejectsDuplicate"}), "Run"),
            (lambda t: t["steps"][0].update({"Run": "go test ./pkg/importguard -run TestGuard/rejectsDuplicateExtra"}), "Run"),
            (lambda t: t["test"].update({"subtest_selector": []}), "selector"),
        ]
        for mutate, diagnostic in mutations:
            altered = copy.deepcopy(plan); mutate(altered["tasks"][0])
            self.assertIn(diagnostic, "\n".join(validate_materialized_plan(altered, root)))
        # Non-subtest Go tests still require a parent and exact -run value.
        task = plan["tasks"][0]
        task["test"].pop("subtest_selector")
        task["test"]["method"] = "TestGuard"
        task["test"]["signature"] = "func TestGuard(t *testing.T) { t.Fatal(\"concrete RED\") }"
        for step in task["steps"]:
            step["Run"] = "go test ./pkg/importguard -run=TestGuard -count=1"
        plan["review_focus"][0]["test"] = "importguard.TestGuard"
        self.assertEqual(validate_materialized_plan(plan, root), [])

    def test_planned_go_subtest_new_file_selector_matches_declaration(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        import copy
        root, plan = self.go_subtest_plan()
        self.assertEqual(validate_materialized_plan(plan, root), [])
        signature = plan["tasks"][0]["test"]["signature"]
        for replacement in (
            signature.replace("TestGuard", "TestOther"),
            signature.replace('"rejectsDuplicate"', '"otherCase"'),
            signature.replace('t.Run("rejectsDuplicate"', 't.Log("rejectsDuplicate"'),
        ):
            altered = copy.deepcopy(plan)
            altered["tasks"][0]["test"]["signature"] = replacement
            self.assertIn("signature", "\n".join(validate_materialized_plan(altered, root)))
        # Round-3 controller ruling replaces scope traversal with explicit
        # declaration/literal bindings; it deliberately does not prove nesting.
        task = plan["tasks"][0]
        task["test"]["signature"] = ('func TestGuard(t *testing.T) { if true { '
                                    't.Run("rejectsDuplicate", func(t *testing.T) { t.Fatal("concrete RED") }) } }')
        self.assertEqual(validate_materialized_plan(plan, root), [])

    def test_planned_go_subtest_existing_suite_and_existing_selector(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        root, plan = self.go_subtest_plan(existing_suite=True)
        self.assertEqual(validate_materialized_plan(plan, root), [])
        test = plan["tasks"][0]["test"]
        # Once implemented, the full selector is checked against source too.
        (root / "guard_test.go").write_text("package importguard\n" + test["signature"])
        test["symbols"]["method"] = "existing"
        self.assertEqual(validate_materialized_plan(plan, root), [])
        (root / "guard_test.go").write_text("package importguard\n" + test["signature"].replace('"rejectsDuplicate"', '"otherCase"'))
        self.assertIn("method", "\n".join(validate_materialized_plan(plan, root)))

    def test_declarative_go_binding_rejects_unrelated_literals_and_unbound_tables(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        import copy
        root, plan = self.go_subtest_plan()
        rejected = {
            "log_then_other_run": ('func TestGuard(t *testing.T) {\n'
                                   '    t.Log("rejectsDuplicate")\n'
                                   '    t.Run("different", func(t *testing.T) {\n'
                                   '        t.Fatal("CONFLICT")\n'
                                   '    })\n}\n'),
            "line_comment_run": ('func TestGuard(t *testing.T) {\n'
                                 '    // t.Run("rejectsDuplicate", func(t *testing.T) {})\n'
                                 '    t.Run("different", func(t *testing.T) {})\n}\n'),
            "block_comment_run": ('func TestGuard(t *testing.T) {\n'
                                  '    /* t.Run("rejectsDuplicate", func(t *testing.T) {}) */\n'
                                  '    t.Run("different", func(t *testing.T) {})\n}\n'),
            "assertion_message_only": ('func TestGuard(t *testing.T) {\n'
                                       '    t.Run("different", func(t *testing.T) { t.Fatalf("rejectsDuplicate") })\n}\n'),
            "table_not_used_by_run": ('func TestGuard(t *testing.T) {\n'
                                      '    cases := []struct{ name string }{{"rejectsDuplicate"}}\n'
                                      '    t.Run("different", func(t *testing.T) { _ = cases })\n}\n'),
            "table_iterated_selector_only_logged": ('func TestGuard(t *testing.T) {\n'
                                                    '    cases := []struct{ name string }{{"different"}}\n'
                                                    '    t.Log("rejectsDuplicate")\n'
                                                    '    for _, tc := range cases { t.Run(tc.name, func(t *testing.T) {}) }\n}\n'),
            "table_wrong_field_passed_to_run": ('func TestGuard(t *testing.T) {\n'
                                                '    cases := []struct{ name, label string }{{"rejectsDuplicate", "x"}}\n'
                                                '    for _, tc := range cases { t.Run(tc.label, func(t *testing.T) {}) }\n}\n'),
            # Round 5: the key field must literally be name/Name and the value
            # must be a bare literal; unrelated fields and expressions fail.
            "keyed_label_field": ('func TestGuard(t *testing.T) {\n'
                                  '    cases := []struct{ name, label string }{{name: "different", label: "rejectsDuplicate"}}\n'
                                  '    for _, tc := range cases { t.Run(tc.label, func(t *testing.T) {}) }\n}\n'),
            "only_label_field": ('func TestGuard(t *testing.T) {\n'
                                 '    cases := []struct{ label string }{{label: "rejectsDuplicate"}}\n'
                                 '    for _, tc := range cases { t.Run(tc.label, func(t *testing.T) {}) }\n}\n'),
            "keyed_want_field": ('func TestGuard(t *testing.T) {\n'
                                 '    cases := []struct{ name, want string }{{name: "different", want: "rejectsDuplicate"}}\n'
                                 '    for _, tc := range cases { t.Run(tc.want, func(t *testing.T) {}) }\n}\n'),
            "keyed_computed_value": ('func TestGuard(t *testing.T) {\n'
                                     '    suffix := ""\n'
                                     '    cases := []struct{ name string }{{name: "rejectsDuplicate" + suffix}}\n'
                                     '    for _, tc := range cases { t.Run(tc.name, func(t *testing.T) {}) }\n}\n'),
            "string_table_computed_value": ('func TestGuard(t *testing.T) {\n'
                                            '    suffix := ""\n'
                                            '    cases := []string{"rejectsDuplicate" + suffix}\n'
                                            '    for _, v := range cases { t.Run(v, func(t *testing.T) {}) }\n}\n'),
            "string_table_call_value": ('func TestGuard(t *testing.T) {\n'
                                        '    cases := []string{wrap("rejectsDuplicate")}\n'
                                        '    for _, v := range cases { t.Run(v, func(t *testing.T) {}) }\n}\n'),
            "index_only_range": ('func TestGuard(t *testing.T) {\n'
                                 '    cases := []struct{ name string }{{"rejectsDuplicate"}}\n'
                                 '    for i := range cases { t.Run(i, func(t *testing.T) {}) }\n}\n'),
            "positional_non_name_field": ('func TestGuard(t *testing.T) {\n'
                                          '    cases := []struct{ want, name string }{{"rejectsDuplicate", "x"}}\n'
                                          '    for _, tc := range cases { t.Run(tc.want, func(t *testing.T) {}) }\n}\n'),
        }
        for label, signature in rejected.items():
            for mode in ("create", "planned-edit", "existing-edit"):
                altered = copy.deepcopy(plan)
                task = altered["tasks"][0]
                task["test"]["signature"] = signature
                path = root / "guard_test.go"
                if path.exists():
                    path.unlink()
                if mode != "create":
                    path.write_text("package importguard\n" + signature)
                    task["files"][0]["action"] = "edit"
                    task["test"]["symbols"]["class"] = "existing"
                    if mode == "existing-edit":
                        task["test"]["symbols"]["method"] = "existing"
                errors = "\n".join(validate_materialized_plan(altered, root))
                self.assertIn("method" if mode == "existing-edit" else "signature", errors, (label, mode))
        accepted = {
            "positional_table": ('func TestGuard(t *testing.T) {\n'
                                 '    cases := []struct {\n'
                                 '        name string\n'
                                 '        want string\n'
                                 '    }{\n'
                                 '        {"rejectsDuplicate", "CONFLICT"},\n'
                                 '        {"acceptsNew", "OK"},\n'
                                 '    }\n'
                                 '    for _, tc := range cases {\n'
                                 '        t.Run(tc.name, func(t *testing.T) {\n'
                                 '            if tc.want != "CONFLICT" { t.Fatal("mismatch") }\n'
                                 '        })\n'
                                 '    }\n}\n'),
            "keyed_table": ('func TestGuard(t *testing.T) {\n'
                            '    cases := []struct{ name string; want string }{\n'
                            '        {name: "rejectsDuplicate", want: "CONFLICT"},\n'
                            '    }\n'
                            '    for _, tc := range cases { t.Run(tc.name, func(t *testing.T) {}) }\n}\n'),
            "capitalized_name_field": ('func TestGuard(t *testing.T) {\n'
                                       '    cases := []struct{ Name string }{{Name: "rejectsDuplicate"}}\n'
                                       '    for _, tc := range cases { t.Run(tc.Name, func(t *testing.T) {}) }\n}\n'),
        }
        for label, signature in accepted.items():
            for mode in ("create", "planned-edit", "existing-edit"):
                altered = copy.deepcopy(plan)
                task = altered["tasks"][0]
                task["test"]["signature"] = signature
                path = root / "guard_test.go"
                if path.exists():
                    path.unlink()
                if mode != "create":
                    path.write_text("package importguard\n" + signature)
                    task["files"][0]["action"] = "edit"
                    task["test"]["symbols"]["class"] = "existing"
                    if mode == "existing-edit":
                        task["test"]["symbols"]["method"] = "existing"
                self.assertEqual(validate_materialized_plan(altered, root), [], (label, mode))

    def test_declarative_go_run_binds_only_actual_go_test_command(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        import copy
        root, plan = self.go_subtest_plan()
        accepted = [
            "go test ./pkg/importguard -run TestGuard/rejectsDuplicate -count=1",
            "cd . && go test ./pkg/importguard -run TestGuard/rejectsDuplicate",
            "CGO_ENABLED=0 go test ./pkg/importguard -run=TestGuard/rejectsDuplicate",
            "go test ./pkg/importguard -count=1 -run TestGuard/rejectsDuplicate # -run TestGuard/other",
            "go test ./pkg/importguard -run TestGuard/rejectsDuplicate | tee -run TestGuard/other",
            "env CGO_ENABLED=0 go test ./pkg/importguard -run TestGuard/rejectsDuplicate",
            "time go test ./pkg/importguard -run TestGuard/rejectsDuplicate",
            "go test ./pkg/importguard --run TestGuard/rejectsDuplicate",
            "go test ./pkg/importguard --run=TestGuard/rejectsDuplicate",
        ]
        for command in accepted:
            altered = copy.deepcopy(plan)
            for step in altered["tasks"][0]["steps"]:
                step["Run"] = command
            self.assertEqual(validate_materialized_plan(altered, root), [], command)
        rejected = [
            'go test ./pkg/importguard ; printf "%s" -run TestGuard/rejectsDuplicate',
            'printf "%s" -run TestGuard/rejectsDuplicate ; go test ./pkg/importguard',
            'go test ./pkg/importguard -run TestGuard/rejectsDuplicate -run TestGuard/other',
            'go test ./pkg/importguard -run TestGuard/rejectsDuplicateExtra',
            'go test ./pkg/importguard -run TestGuard/other # TestGuard/rejectsDuplicate',
            'go test ./pkg/importguard -run TestGuard/other ; printf "%s" -run TestGuard/rejectsDuplicate',
            'echo go test ./pkg/importguard -run TestGuard/rejectsDuplicate',
            'go test ./pkg/importguard -run TestGuard/rejectsDuplicate && go test ./pkg/importguard -run TestGuard/rejectsDuplicate',
            'go test ./pkg/importguard -run TestGuard/rejectsDuplicate -run',
            'go test ./pkg/importguard --run TestGuard/rejectsDuplicate --run',
            'go test ./pkg/importguard -run',
            'env -i go test ./pkg/importguard -run TestGuard/rejectsDuplicate',
            'timeout 10 go test ./pkg/importguard -run TestGuard/rejectsDuplicate',
        ]
        for command in rejected:
            altered = copy.deepcopy(plan)
            for step in altered["tasks"][0]["steps"]:
                step["Run"] = command
            self.assertIn("Run", "\n".join(validate_materialized_plan(altered, root)), command)

    def test_jdk_exact_build_number_and_mutable_boundaries(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        import copy
        root, plan = self.filled_plan()
        for tool in ("Java", "JDK"):
            for value in ("21.0.8+9", "21.0.8+10", "21+35", "21.0.8"):
                altered = copy.deepcopy(plan); altered["versions"][tool] = value
                self.assertEqual(validate_materialized_plan(altered, root), [], value)
            for value in ("21.0.8+latest", "21.0.8+9-SNAPSHOT", "21.0.8+", "21.0.8+9.1", "21.0.8+*", "21.0.8+nightly", "[21,22)"):
                altered = copy.deepcopy(plan); altered["versions"][tool] = value
                self.assertIn("versions", "\n".join(validate_materialized_plan(altered, root)), value)

    def filled_plan(self):
        import hashlib
        root = self.tmp
        subprocess.run(["git", "init", "-q", str(root)], check=True)
        for name, content in (("source.txt", "signature: execute()\n"), ("go.sum", "frozen dependency\n"), ("schema.sql", "frozen SQL\n"), ("contract.proto", "frozen Proto\n")):
            (root / name).write_text(content, encoding="utf-8")
        subprocess.run(["git", "add", "source.txt", "go.sum", "schema.sql", "contract.proto"], cwd=root, check=True)
        # A temporary fixture commit via plumbing: no hooks/config/signing changes
        # and no commit in the user's checkout.
        tree = subprocess.check_output(["git", "write-tree"], cwd=root, text=True).strip()
        import os
        env = dict(os.environ, GIT_AUTHOR_NAME="Fixture", GIT_AUTHOR_EMAIL="fixture@example.invalid", GIT_COMMITTER_NAME="Fixture", GIT_COMMITTER_EMAIL="fixture@example.invalid")
        sha = subprocess.check_output(["git", "commit-tree", tree], cwd=root, input="fixture\n", text=True, env=env).strip()
        subprocess.run(["git", "update-ref", "HEAD", sha], cwd=root, check=True)
        digest = lambda name: hashlib.sha256((root / name).read_bytes()).hexdigest()
        collection = lambda name: hashlib.sha256((digest(name) + "  " + name + "\n").encode()).hexdigest()
        manifest = {"git_sha": sha, "schema_sha256": collection("schema.sql"), "proto_sha256": collection("contract.proto"), "go_sum_sha256": digest("go.sum"),
            "docker_image_digests": {"fixture-image": "sha256:" + "1" * 64}, "kafka_topics": ["fixture-fact"], "rocketmq_topics": ["fixture-wakeup"], "consumer_groups": ["fixture-worker"],
            "test_commands": ["fixture-test"], "test_results": [{"command": "fixture-test", "exit_code": 0, "status": "PASS", "evidence_paths": ["fixture-log.txt"], "unverified": ["offline fixture only; runtime not asserted"]}],
            "known_limits": ["fixture only"], "rollback_entrypoints": ["fixture rollback"]}
        (root / "freeze.json").write_text(json.dumps(manifest), encoding="utf-8")
        from tools.verify.platform_plan_docs import _census_listing
        # The census binds git's object ids, which is what the verifier
        # recomputes from the frozen commit without reading this checkout.
        blob = lambda name: subprocess.check_output(
            ["git", "hash-object", "--", name], cwd=root, text=True).strip()
        census = [(name, blob(name)) for name in ("source.txt", "go.sum", "schema.sql", "contract.proto")]
        plan = {
            "r4_base_sha": sha, "manifest_path": "freeze.json", "manifest_sha256": digest("freeze.json"),
            "r4_owned_digest": hashlib.sha256(_census_listing(census).encode("utf-8")).hexdigest(),
            "schema_files": ["schema.sql"], "proto_files": ["contract.proto"],
            "versions": {"buf": "1.36.0", "Spring Boot": "3.5.0", "MyBatis": "3.0.4", "Flyway": "11.1.0", "RocketMQ": "5.1.0"},
            "tasks": [{"id": "T1", "files": [{"path": "source.txt", "action": "edit"}, {"path": "SourceTest.java", "action": "create"}],
                "signatures": ["execute()"], "field_numbers": {"request_id": 1},
                "test": {"path": "SourceTest.java", "class": "SourceTest", "method": "rejectsDuplicate", "symbols": {"class": "planned", "method": "planned"}, "signature": "void rejectsDuplicate()", "assertions": [{"expression": "duplicateResult.status", "expected": "CONFLICT"}]},
                "fixtures": [{"path": "source.txt", "action": "read"}], "prerequisites": ["isolated local fake; no network"],
                "cleanup": "python3 -c 'print(\"owned fixture requires no cleanup\")'",
                "steps": [{"phase": "RED", "Run": "./gradlew test --tests SourceTest.rejectsDuplicate", "expected": "FAIL: duplicate accepted"}, {"phase": "GREEN", "Run": "./gradlew test --tests SourceTest.rejectsDuplicate", "expected": "PASS"}]}],
            "review_focus": [{"case": "duplicate", "owner": "T1", "test": "SourceTest.rejectsDuplicate"}],
        }
        return root, plan

    def test_filled_plan_rejects_bad_ancestry_and_checksum_drift(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        root, plan = self.filled_plan()
        for field, value in (("r4_base_sha", "f" * 40), ("manifest_sha256", "0" * 64)):
            changed = json.loads(json.dumps(plan)); changed[field] = value
            self.assertIn(field, "\n".join(validate_materialized_plan(changed, root)))
        for name in ("source.txt", "go.sum", "schema.sql", "contract.proto"):
            original = (root / name).read_bytes()
            (root / name).write_bytes(original + b"drift")
            self.assertIn("R4-owned", "\n".join(validate_materialized_plan(plan, root)))
            (root / name).write_bytes(original)
        changed = json.loads(json.dumps(plan)); changed["r4_owned_digest"] = "0" * 64
        self.assertIn("census drift", "\n".join(validate_materialized_plan(changed, root)))
        # An embedded map is the old shape; it must not silently pass as the digest.
        changed = json.loads(json.dumps(plan)); changed["r4_owned_hashes"] = {"source.txt": "0" * 64}
        self.assertIn("r4_owned_hashes", "\n".join(validate_materialized_plan(changed, root)))

    def test_staged_rename_is_drift_not_a_quiet_path_swap(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        root, plan = self.filled_plan()
        # Stage the manifest so git sees the rename as a pure rename: with
        # rename detection on, `git diff` then reports only the new path, and a
        # census file nothing else reads would leave the check silently.
        subprocess.run(["git", "add", "-A"], cwd=root, check=True)
        (root / "go.sum").rename(root / "go.sum.bak")
        subprocess.run(["git", "add", "-A"], cwd=root, check=True)
        self.assertIn("R4-owned hash drift: go.sum",
                      "\n".join(validate_materialized_plan(plan, root)))

    def test_existing_test_binding_requires_class_and_method_source(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        import copy
        root, plan = self.filled_plan()
        task = plan["tasks"][0]
        task["files"] = [{"path": "source.txt", "action": "read"}]
        task["test"]["path"] = "source.txt"
        task["test"]["symbols"] = {"class": "existing", "method": "existing"}
        self.assertIn("class", "\n".join(validate_materialized_plan(plan, root)))
        self.assertIn("method", "\n".join(validate_materialized_plan(plan, root)))
        task["test"] = {"path": "source.txt", "class": "signature", "method": "execute", "symbols": {"class": "existing", "method": "existing"}}
        plan["review_focus"][0]["test"] = "signature.execute"
        for step in task["steps"]:
            step["Run"] = "python3 -c 'print(\"signature.execute\")'"
        self.assertEqual(validate_materialized_plan(plan, root), [])
        altered = copy.deepcopy(plan)
        altered["tasks"][0]["test"]["class"] = "not-in-source"
        self.assertIn("class", "\n".join(validate_materialized_plan(altered, root)))

    def test_materialized_manifest_cannot_retain_placeholder_topics(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        import hashlib
        root, plan = self.filled_plan()
        manifest = json.loads((root / "freeze.json").read_text())
        manifest["rocketmq_topics"] = ["待冻结绑定"]
        (root / "freeze.json").write_text(json.dumps(manifest))
        plan["manifest_sha256"] = hashlib.sha256((root / "freeze.json").read_bytes()).hexdigest()
        self.assertIn("placeholder", "\n".join(validate_materialized_plan(plan, root)))

    def test_materialized_manifest_results_and_real_checksums_required(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        import hashlib
        root, plan = self.filled_plan()
        original = json.loads((root / "freeze.json").read_text())
        for field, value in (("test_results", []), ("test_results", [{"status": "NOT_RUN", "exit_code": None}]), ("docker_image_digests", {"image": "latest"}), ("schema_sha256", "0" * 64), ("proto_sha256", "0" * 64), ("go_sum_sha256", "0" * 64), ("known_limits", [])):
            changed = dict(original); changed[field] = value
            (root / "freeze.json").write_text(json.dumps(changed))
            plan["manifest_sha256"] = hashlib.sha256((root / "freeze.json").read_bytes()).hexdigest()
            self.assertIn(field, "\n".join(validate_materialized_plan(plan, root)))

    def test_materialized_malformed_shapes_fail_without_traceback(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        import copy
        root, plan = self.filled_plan()
        for change in (
            lambda p: p["tasks"][0]["test"].update({"method": []}),
            lambda p: p["tasks"][0].update({"field_numbers": {"request": []}}),
            lambda p: p["review_focus"][0].update({"owner": []}),
            lambda p: p["review_focus"][0].update({"test": []}),
            lambda p: p["tasks"][0].update({"id": []}),
            lambda p: p.update({"tasks": [None]}),
            lambda p: p.update({"schema_files": [None]}),
        ):
            changed = copy.deepcopy(plan); change(changed)
            self.assertTrue(validate_materialized_plan(changed, root))

    def test_materialized_cli_success_and_fail_closed(self):
        root, plan = self.filled_plan()
        ledger = root / "ledger.json"
        ledger.write_text(json.dumps(plan))
        command = [sys.executable, str(SCRIPT), "--materialized-plan", str(ledger), "--repo", str(root)]
        result = subprocess.run(command, capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("local preflight PASS", result.stdout)
        for bad in ('{"tasks":[]}', '{broken', '{"tasks":[],"tasks":[]}'):
            ledger.write_text(bad)
            result = subprocess.run(command, capture_output=True, text=True)
            self.assertEqual(result.returncode, 1)
            self.assertNotIn("Traceback", result.stderr)
        ledger.unlink()
        result = subprocess.run(command, capture_output=True, text=True)
        self.assertEqual(result.returncode, 1)
        self.assertNotIn("Traceback", result.stderr)

    def test_materialized_rejects_rehashed_source_symlinks_and_nonancestor(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        import copy
        import hashlib
        import os
        root, plan = self.filled_plan()
        changed = copy.deepcopy(plan)
        (root / "source.txt").write_text("changed source")
        # Re-hashing the working tree does not help: the digest is the frozen
        # tree's, and the frozen object at r4_base_sha still disagrees.
        changed["r4_owned_digest"] = hashlib.sha256(
            (root / "source.txt").read_bytes()).hexdigest()
        self.assertIn("R4-owned", "\n".join(validate_materialized_plan(changed, root)))
        (root / "source.txt").unlink()
        (root / "source.txt").symlink_to(root / "go.sum")
        self.assertIn("symlink", "\n".join(validate_materialized_plan(plan, root)))
        tree = subprocess.check_output(["git", "write-tree"], cwd=root, text=True).strip()
        env = dict(os.environ, GIT_AUTHOR_NAME="Fixture", GIT_AUTHOR_EMAIL="fixture@example.invalid", GIT_COMMITTER_NAME="Fixture", GIT_COMMITTER_EMAIL="fixture@example.invalid")
        unrelated = subprocess.check_output(["git", "commit-tree", tree], cwd=root, input="unrelated\n", text=True, env=env).strip()
        changed["r4_base_sha"] = unrelated
        self.assertIn("non-ancestor", "\n".join(validate_materialized_plan(changed, root)))

    def test_filled_plan_rejects_placeholders_runs_owners_and_unbound_files(self):
        from tools.verify.platform_plan_docs import validate_materialized_plan
        root, plan = self.filled_plan()
        import copy
        changes = [
            (lambda p: p["tasks"][0].update({"signatures": ["..."]}), "placeholder"),
            (lambda p: p["tasks"][0]["test"].update({"method": "corresponding tests"}), "placeholder"),
            (lambda p: p["tasks"][0]["steps"][0].pop("Run"), "Run"),
            (lambda p: p["tasks"][0]["steps"][1].update({"Run": ""}), "Run"),
            (lambda p: p["review_focus"][0].pop("owner"), "owner"),
            (lambda p: p["review_focus"][0].update({"owner": "T99"}), "owner"),
            (lambda p: p["tasks"][0]["files"][0].update({"path": "missing.java"}), "real file"),
            (lambda p: p["tasks"][0]["files"][1].update({"path": "../escape.java"}), "path"),
            (lambda p: p["tasks"][0].pop("cleanup"), "cleanup"),
            (lambda p: p["tasks"][0].update({"fixtures": []}), "fixtures"),
            (lambda p: p["tasks"][0].update({"prerequisites": []}), "prerequisites"),
            (lambda p: p["tasks"][0]["test"].pop("class"), "class"),
            (lambda p: p["versions"].update({"buf": "latest"}), "versions"),
            (lambda p: p["versions"].pop("Spring Boot"), "Spring Boot"),
            (lambda p: p.update({"schema_files": []}), "schema_files"),
            (lambda p: p["tasks"][0].update({"field_numbers": {"request_id": 0}}), "field_numbers"),
        ]
        for change, diagnostic in changes:
            altered = copy.deepcopy(plan); change(altered)
            self.assertIn(diagnostic, "\n".join(validate_materialized_plan(altered, root)))
        for malformed in (None, [], {}, {"tasks": [None]}):
            self.assertTrue(validate_materialized_plan(malformed, root))


class PostR4OwnershipGateTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve()

    def test_ownership_schema_is_closed_nonblank_and_aggregated(self):
        schema_path = ROOT / "docs/architecture/planning/review-focus-ownership.schema.json"
        self.assertEqual(validate_documents([schema_path]), [])
        original = json.loads(schema_path.read_text())
        import copy
        for change in (lambda p: p["items"].update(additionalProperties=True),
                       lambda p: p.update(minItems=0),
                       lambda p: p["items"]["required"].remove("command"),
                       lambda p: p["items"]["properties"]["task"].update(pattern=".*"),
                       lambda p: p["items"].update({"$ref": "other.json"})):
            altered = copy.deepcopy(original)
            change(altered)
            local = self.root / schema_path.name
            local.write_text(json.dumps(altered))
            self.assertTrue(validate_documents([local]))
        self.assertIn(str(schema_path.relative_to(ROOT)), (ROOT / "Makefile").read_text())

    def test_explicit_template_placeholders_remain_allowed_not_executable(self):
        from tools.verify.tests.test_post_r4_plan_materializer import template_text
        path = self.root / "template.md"
        text = template_text({"format": "post-r4-plan/v1", "tasks": [{"id": "T1", "executable": False}], "notes": "... corresponding tests TODO"})
        path.write_text(text)
        self.assertEqual(validate_documents([path]), [])
        path.write_text(text.replace('"executable": false', '"executable": true'))
        self.assertIn("POST-R4 TEMPLATE", "\n".join(validate_documents([path])))

    def test_bound_markdown_rejects_missing_owner_command_aggregate_and_provenance(self):
        from tools.verify.tests.test_post_r4_plan_materializer import synthetic_fixture, template_text
        from tools.verify.post_r4_plan_materializer import materialize
        manifest, _, plan = synthetic_fixture(self.root)
        template = self.root / "template.md"
        template.write_text(template_text(plan))
        output = materialize(manifest, [template], self.root / "out")[0]
        original = output.read_text()
        self.assertEqual(validate_documents([output]), [])
        for old, new, diagnostic in (
                ("| duplicate | T1 |", "| duplicate |  |", "Ownership"),
                ("## Aggregate Verification", "## Omitted Verification", "aggregate"),
                ('"manifest_sha256":', '"omitted_checksum":', "provenance"),
                ("## Global Constraints", "TODO\n\n## Global Constraints", "placeholder"),
                ("(./gradlew test --tests SourceTest.rejectsDuplicate)", "echo PASS", "aggregate")):
            output.write_text(original.replace(old, new))
            self.assertIn(diagnostic, "\n".join(validate_documents([output])))

    def test_make_target_runs_both_suites_and_stops_on_failure(self):
        import os
        import shutil
        make = shutil.which("make")
        self.assertIsNotNone(make)
        # Exercise the real Makefile recipe with a synthetic python3 executable.
        # No suites recursively invoke themselves and no dependencies are installed.
        fake = self.root / "python3"
        fake.write_text("#!/bin/sh\n"
                        "printf '%s\\n' \"$*\" >> \"$VERIFY_LOG\"\n"
                        "if [ \"${VERIFY_FAIL:-}\" = \"$*\" ]; then exit 7; fi\n")
        fake.chmod(0o755)
        log = self.root / "calls.txt"
        env = dict(os.environ, PATH=str(self.root) + os.pathsep + os.environ["PATH"], VERIFY_LOG=str(log))
        suites = ["-m unittest tools.verify.tests.test_post_r4_plan_materializer -v",
                  "-m unittest tools.verify.tests.test_platform_plan_docs -v"]
        result = subprocess.run([make, "-f", str(ROOT / "Makefile"), "verify-platform-plans"],
                                cwd=self.root, env=env, capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        calls = log.read_text().splitlines()
        for suite in suites:
            self.assertIn(suite, calls)
        self.assertTrue(any(call.startswith("tools/verify/platform_plan_docs.py ") for call in calls))
        for suite in suites:
            log.unlink()
            failed_env = dict(env, VERIFY_FAIL=suite)
            result = subprocess.run([make, "-f", str(ROOT / "Makefile"), "verify-platform-plans"],
                                    cwd=self.root, env=failed_env, capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("Error 7", result.stderr)
            self.assertEqual(log.read_text().splitlines()[-1], suite)

    def test_versioned_json_ledger_requires_review_commands_without_weakening_legacy(self):
        from tools.verify.tests.test_post_r4_plan_materializer import synthetic_fixture
        from tools.verify.platform_plan_docs import validate_materialized_plan, _census_listing
        import hashlib
        manifest_path, manifest, plan = synthetic_fixture(self.root)
        plan.update(manifest_path="freeze.json", manifest_sha256=hashlib.sha256(manifest_path.read_bytes()).hexdigest(),
                    r4_base_sha=manifest["git_sha"], r4_owned_digest=hashlib.sha256(_census_listing(
                        [(name, subprocess.check_output(["git", "hash-object", "--", name],
                                                        cwd=self.root, text=True).strip())
                         for name in ("source.txt", "schema.sql", "contract.proto", "go.sum")]).encode("utf-8")).hexdigest())
        self.assertEqual(validate_materialized_plan(plan, self.root), [])
        plan["review_focus"][0].pop("command")
        self.assertIn("Review Focus", "\n".join(validate_materialized_plan(plan, self.root)))
        plan.pop("format")
        self.assertEqual(validate_materialized_plan(plan, self.root), [])

    def test_markdown_materialized_cli_rechecks_git_and_manifest(self):
        from tools.verify.tests.test_post_r4_plan_materializer import synthetic_fixture, template_text
        from tools.verify.post_r4_plan_materializer import materialize
        manifest, _, plan = synthetic_fixture(self.root)
        template = self.root / "template.md"
        template.write_text(template_text(plan))
        output = materialize(manifest, [template], self.root / "out")[0]
        command = [sys.executable, str(SCRIPT), "--materialized-plan", str(output), "--repo", str(self.root)]
        result = subprocess.run(command, capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        (self.root / "source.txt").write_text("drift")
        result = subprocess.run(command, capture_output=True, text=True)
        self.assertEqual(result.returncode, 1)
        self.assertIn("R4-owned hash drift", result.stderr)


if __name__ == "__main__":
    unittest.main()
