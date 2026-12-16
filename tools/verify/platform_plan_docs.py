#!/usr/bin/env python3
"""Read-only, stdlib structure gate for pre-R4 plans and the freeze schema.

This checks documentation structure and optional read-only local post-R4 plan
bindings, not business correctness, executable commands or runtime acceptance.
Task checkboxes are status fields in the approved preparation plan. Concrete
contract declarations must carry 待冻结绑定 on the same line/table row; a global
warning must not exempt guesses elsewhere. Python/shell example strings and
historical prose references are not contract declarations.
"""
import argparse
import hashlib
import json
import math
from pathlib import Path
import re
import shlex
import subprocess
import sys


BINDING_MARKER = "待冻结绑定"
REQUIRED_SECTIONS = ("Global Constraints", "Review Focus")
R4_GATE_SECTIONS = (
    "Broker healthy", "Business traffic switched",
    "秒杀 Producer/Consumer 源码与运行证据", "旧 Kafka 入场冻结和排空边界",
    "Pending/Outbox 运输版本", "ACK/不 ACK 重投", "Delay",
    "普通订单/充值/月卡履约", "报价与支付截止", "库存来源与销售模式",
    "对账和恢复", "回退入口", "真实命令、退出码和未验证项", "冻结 Manifest",
)
# Local requirement phrases identify checklist contracts, not evidence truth.
# Each tuple must occur together in one unfenced item in its own section.
R4_PROOF_REQUIREMENTS = {
    "秒杀 Producer/Consumer 源码与运行证据": (
        ("source-metadata", ("相对路径", "符号", "行范围", "文件摘要", "候选 SHA")),
        ("source-call-chain", ("Producer", "Publish", "Consumer", "Receive", "Handler", "Reserve")),
        ("runtime-pause-resume", ("暂停 Consumer", "queued/pending", "恢复 Consumer", "voucher/event ID", "ticket/create intent", "订单权威落库")),
        ("negative-single-transport", ("唯一运输路径", "失败关闭", "没有双发", "盲目 Release", "不确定")),
        ("negative-policy-not-ready", ("Reserve 前冻结", "not-ready", "不能调用旧建单/15 分钟")),
    ),
    "Business traffic switched": (
        ("runtime-seckill-command", ("RocketMQ Producer", "独立 Consumer", "SQL ticket/create intent", "订单权威 RPC", "不用手工 policy1")),
        ("runtime-order-command", ("事务任务/outbox", "RocketMQ", "独立 worker", "受保护 RPC", "SQL 终态")),
        ("source-effective-config", ("源码开关解析", "启动布局校验", "生产进程有效配置", "实际路由", "本 run")),
    ),
    "旧 Kafka 入场冻结和排空边界": (
        ("legacy-partition-drain", ("冻结旧 Producer", "partition", "offset", "committed offset", "lag=0", "原始读取命令")),
        ("legacy-pending-intents", ("pending=0", "建单/回补/补偿意图=0", "发送结果未知", "阻断")),
    ),
    "Pending/Outbox 运输版本": (
        ("transport-policy-raw", ("不可变原文", "transport_version", "policy_version", "legacy Kafka", "部分/未知版本拒绝")),
    ),
    "ACK/不 ACK 重投": (
        ("ack-after-durable-commit", ("耐久隔离原文提交成功后才 ACK", "普通依赖故障不 ACK", "逐条分流")),
        ("ack-negative-redelivery", ("invisible", "同消息重投", "业务幂等", "实际观察记录")),
        ("runtime-run-ack-proof", ("发布前日志 byte offset", "broker ID", "独立 worker", "ACK confirmed", "不能证明 ACK")),
    ),
    "Delay": (
        ("delay-window-routing", ("24 小时", "留 SQL", "NORMAL 唤醒", "原截止/原文不变")),
        ("runtime-delay-negative", ("投递时刻", "最早 Receive", "提前/迟到/重复/乱序", "停机", "重新读取 SQL")),
    ),
    "普通订单/充值/月卡履约": (
        ("runtime-fulfillment-command", ("充值 credit", "月卡 subscription", "独立 worker", "token RPC", "Store→终态")),
        ("negative-worker-authority", ("旧执行 loop 互斥", "不直接写 SQL", "错 aggregate", "无副作用", "不假 ACK")),
    ),
    "报价与支付截止": (
        ("quote-negative-boundaries", ("D+30min", "排队跨 D", "锁交错", "终态零改价", "不重扣库存")),
    ),
    "库存来源与销售模式": (
        ("inventory-negative-census", ("bounded census", "pending→ticket", "recovery_blocked", "不能部分扫描", "End 删除 live keys")),
    ),
    "对账和恢复": (
        ("recovery-negative-requeue", ("原文", "幂等锚", "generation/终态", "审计", "不能编辑", "不自动复活")),
    ),
    "回退入口": (
        ("rollback-negative-env-only", ("Kafka 不安全", "fail-closed", "不能把新策略降", "停流修复")),
    ),
    "真实命令、退出码和未验证项": (
        ("command-exit-unverified", ("精确命令", "源码 SHA", "退出码", "未运行用 null", "原始证据路径/hash", "未验证原因")),
    ),
}
MANIFEST_TYPES = {
    "git_sha": "string", "schema_sha256": "string", "proto_sha256": "string",
    "go_sum_sha256": "string", "docker_image_digests": "object",
    "kafka_topics": "array", "rocketmq_topics": "array", "consumer_groups": "array",
    "test_commands": "array", "test_results": "array", "known_limits": "array",
    "rollback_entrypoints": "array",
}
OWNERSHIP_COLUMNS = ("Focus case", "Task", "Exact test/command")
# Prose plans that carry a `PLAN STATUS: POST-R4 TEMPLATE` marker but no
# ```post-r4-plan fence. The marker must stay present; removing it must not
# silently turn deferred bindings into executable work.
PROSE_TEMPLATE_PLANS = frozenset({
    "2026-12-01-身份契约与Java工程基础.md",
    "2026-12-01-Java商城与交易核心.md",
    "2026-12-01-事件分析AI客服前端与K8s.md",
})
# Only the pre-R4 preparation plan claims its cited tests already exist. Later
# plans cite tests they will create (R4 freeze / templates), so they are not
# resolved against the current tree here.
OWNERSHIP_TESTS_MUST_EXIST = frozenset({"2026-12-01-R4前设计与验收准备.md"})
UNITTEST_MODULE = re.compile(r"python3\s+-m\s+unittest\s+([A-Za-z0-9_.]+)")
TEST_DEFINITION = re.compile(r"^[ \t]*def[ \t]+(test_[A-Za-z0-9_]+)[ \t]*\(", re.M)
OWNERSHIP_TEST_NAME = re.compile(r"(?<![\w])(test_[A-Za-z0-9_]+)")
ASSET_COLUMNS = (
    "current_path", "classification", "target_path", "move_trigger",
    "compatibility_updates", "verification_command",
)
ASSET_CLASSIFICATIONS = {"retain", "move", "extract", "extend", "replace", "new"}
EXISTING_ASSET_PATHS = (
    "pkg/observability", "pkg/metrics", "pkg/trace", "pkg/kafka", "pkg/importguard",
    "services/agent", "services/billing/internal/outbox", "services/billing/internal/consumer",
    "deploy/langfuse", "eval/ai-gateway",
    "proto/mall/v1", "pkg/proto/billing/v1", "services/mall-gen",
)
# Historical evidence and deployment remain in place, including descendants.
PRESERVED_ASSET_ROOTS = ("eval/ai-gateway", "docs/ai-gateway", "deploy/langfuse")
MOVE_UPDATES = ("CI", "Docker", "go:embed", "Buf", "Import Guard", "scripts", "documentation links")
MOVE_CHECKLIST_REQUIREMENTS = {
    "Move Principles": (
        ("separate-behavior", ("路径移动与行为修改分开", "独立变更")),
        ("regenerate-only", ("生成代码只由源契约再生成", "禁止手改")),
        ("java-acceptance-first", ("旧 Go 商城只有 Java 验收通过后才移动", "切流", "单一写权威")),
    ),
    "Per-move Updates": (
        ("CI", ("CI", "工作目录", "路径过滤", "退出码")),
        ("Docker", ("Docker", "Context", "COPY", "退出码")),
        ("go:embed", ("go:embed", "Vite", "dist", "旧 URL")),
        ("Buf", ("Buf", "源契约", "生成配置", "Go/Java", "兼容")),
        ("Import Guard", ("Import Guard", "旧/新路径", "扫描根", "哨兵")),
        ("scripts", ("scripts", "入口", "相对路径", "退出码")),
        ("documentation links", ("documentation links", "链接", "冻结证据", "不重写")),
    ),
    "Verification Evidence": (
        ("command-results", ("精确命令", "退出码", "未运行", "未验证原因", "SHA")),
    ),
}
DOMAIN_REQUIREMENTS = {
    "identity-workspace-model.md": {
        "Identity authority": ("Keycloak", "标准 OIDC", "不自研认证协议", "基础平台角色", "ShopMember", "本地验签"),
        "Workspace isolation": ("PERSONAL", "ORGANIZATION", "Member", "Billing Account", "API Key", "余额", "套餐", "账单", "普通商城买家不需要 Workspace"),
        "Legacy tenant mapping": ("旧 `tenant_id` 仅映射 AI `workspace_id`", "buyer_subject_id", "merchant_id", "shop_id", "物理列名可以暂时保留"),
        "Identity derivation": ("不能信任客户端请求体", "已验证的 API Key", "JWT 成员关系", "服务上下文"),
    },
    "commerce-aggregate-model.md": {
        "Platform checkout": ("跨商家购物车", "Checkout → MerchantOrder → OrderLine", "physical", "AI-credit", "subscription"),
        "Money and refunds": ("仅人民币", "RMB", "不实现税费引擎", "简单运费接口", "订单项和数量级部分退款", "不构成商家资金结算账本", "不实现平台佣金", "商家应收", "结算周期", "提现", "真实分账/打款"),
        "Inventory authority": ("allocation_id", "reservation_id", "Trade", "Go Seckill", "单一写权威", "活动仍开放", "活动结束"),
        "AI fulfillment": ("orderNo:lineNo", "Go Billing", "同一幂等键", "Java 不直接写 Billing 表", "Kafka", "Outbox"),
    },
    "state-machines.md": {
        "Transition authority": ("同事务", "Outbox", "Broker Message ID", "不作业务幂等键", "定期对账", "不自动复活终态"),
    },
    "authorization-matrix.md": {
        "Identity boundary": ("workspace_id", "buyer_subject_id", "merchant_id", "shop_id", "subject_id", "Keycloak 基础角色", "ShopMember/对象权限分离", "拒绝优先"),
        "Agent confirmation": ("结构化意图", "重查价格、库存、权限、状态和版本", "命令哈希", "用户明确确认", "一次性令牌", "主体、对象、命令哈希、版本和期限", "幂等键", "AI 无权直接批准退款、改价或商家审批", "Langfuse", "不直接读写商城表"),
    },
}
# Machine-checkable normative invariants. Only tagged ```normative blocks are
# authoritative; prose is explanatory and never parsed for polarity.
NORMATIVE_SUBJECTS = {
    "tenant-ownership": "forbid",
    "checkout-merchant-splitting": "require",
    "rocketmq-state-authority": "forbid",
    "request-body-identity": "forbid",
}
DOMAIN_NORMATIVE_SUBJECTS = {
    "identity-workspace-model.md": ("tenant-ownership", "request-body-identity"),
    "commerce-aggregate-model.md": ("checkout-merchant-splitting",),
    "state-machines.md": ("rocketmq-state-authority",),
    "authorization-matrix.md": ("request-body-identity",),
}
NORMATIVE_FIELDS = ("subject", "polarity", "claim")
NORMATIVE_POLARITIES = ("require", "forbid")
NORMATIVE_ENTRY = re.compile(
    r"^\s*(?P<key>[A-Za-z][A-Za-z_-]*)\s*[:：]\s*(?P<value>.+?)\s*$"
)


def _normative_entries(text):
    """Parse tagged ```normative blocks; malformed entries fail closed.

    Returns (declarations, errors) where declarations are (line, fields) pairs.
    Prose outside these blocks is never inspected.
    """
    declarations = []
    errors = []
    fence = None
    is_normative = False
    chunk = []

    def flush_chunk():
        if not chunk:
            return
        number = chunk[0][0]
        fields = {}
        malformed = None
        for _, line in chunk:
            match = NORMATIVE_ENTRY.match(line)
            if not match:
                malformed = line.strip()
                break
            key = match.group("key").lower()
            value = match.group("value").strip()
            if key not in NORMATIVE_FIELDS or key in fields or not value:
                malformed = line.strip()
                break
            fields[key] = value
        if malformed is not None or set(fields) != set(NORMATIVE_FIELDS):
            errors.append((number, "normative block: malformed declaration: "
                           + (malformed or chunk[0][1].strip())))
        else:
            declarations.append((number, fields))
        chunk.clear()

    for number, line in enumerate(text.splitlines(), 1):
        match = FENCE.match(line)
        if fence is None and match:
            fence = match.group(1)
            is_normative = match.group(2).strip().split(" ", 1)[0].lower() == "normative"
            continue
        if fence is not None and match:
            closing = match.group(1)
            if (closing[0] == fence[0] and len(closing) >= len(fence)
                    and not match.group(2).strip()):
                flush_chunk()
                fence = None
                is_normative = False
                continue
        if not is_normative:
            continue
        if line.strip():
            chunk.append((number, line))
        else:
            flush_chunk()
    flush_chunk()
    if fence is not None and is_normative:
        errors.append((number if chunk else None,
                       "normative block: unterminated normative block"))
    return declarations, errors


def _normative_subjects(path):
    if path.name == "README.md" and path.parent.name == "contracts":
        return ("request-body-identity", "tenant-ownership", "rocketmq-state-authority")
    return DOMAIN_NORMATIVE_SUBJECTS.get(path.name)


def _normative_block_errors(path, text):
    """Enforce the declared invariants for one domain document.

    Only the four design-critical subjects are known. Unknown subjects,
    ambiguous polarity values, conflicting polarity and missing required
    invariants are rejected with a diagnostic naming the declaration.
    """
    if not _normative_subjects(path):
        return []
    declarations, errors = _normative_entries(text)
    declared = {}
    for number, fields in declarations:
        subject = fields["subject"]
        polarity = fields["polarity"]
        if subject not in NORMATIVE_SUBJECTS:
            errors.append((number, f"normative block: unknown subject: {subject}"))
            continue
        if polarity not in NORMATIVE_POLARITIES:
            errors.append((number, f"normative block: ambiguous polarity: {polarity}"))
            continue
        declared.setdefault(subject, []).append((number, polarity))
    for subject, values in declared.items():
        polarities = sorted({polarity for _, polarity in values})
        if len(polarities) > 1:
            errors.append((values[0][0],
                           f"normative block: conflicting polarity for subject {subject}: "
                           + ", ".join(polarities)))
        expected = NORMATIVE_SUBJECTS[subject]
        if not any(polarity == expected for _, polarity in values):
            errors.append((values[0][0],
                           f"normative block: subject {subject} requires polarity {expected}, "
                           f"found " + ", ".join(polarity for _, polarity in values)))
    for subject in _normative_subjects(path):
        if subject not in declared:
            errors.append((None, f"normative block: missing required invariant: "
                                 f"{subject} (polarity {NORMATIVE_SUBJECTS[subject]})"))
    return errors


def _normative_conflict_errors(documents):
    """A known subject may not carry conflicting polarity across documents."""
    polarities = {}
    for path, text in documents:
        if not _normative_subjects(path):
            continue
        visible = re.sub(r"<!--[\s\S]*?-->", lambda match: "\n" * match.group().count("\n"), text)
        declarations, _ = _normative_entries(visible)
        for _, fields in declarations:
            subject, polarity = fields["subject"], fields["polarity"]
            if subject in NORMATIVE_SUBJECTS and polarity in NORMATIVE_POLARITIES:
                polarities.setdefault(subject, set()).add(polarity)
    return [f"normative block: conflicting polarity for subject {subject} across documents: "
            + ", ".join(sorted(values))
            for subject, values in polarities.items() if len(values) > 1]


STABLE_IDENTIFIERS = (
    "subject_id", "workspace_id", "merchant_id", "shop_id", "allocation_id",
    "reservation_id", "checkout_id", "merchant_order_id", "fulfillment_group_id", "refund_id",
)
STATE_MACHINE_NAMES = ("Order", "Payment", "Fulfillment", "AfterSale", "Coupon", "Review", "Conversation")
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
AUTH_ROLES = (
    "Customer", "Shop Owner", "Shop Admin", "Shop Product Manager", "Shop Order Operator",
    "Shop Customer Service", "Platform Operator", "Platform Admin",
    "AI Workspace Owner", "AI Workspace Developer", "AI Workspace Billing Viewer",
)
REPOSITORY_ROOT = Path(__file__).resolve().parents[2]
HEADING = re.compile(r"^\s{0,3}(#{1,6})\s+(.+?)\s*#*\s*$")
FENCE = re.compile(r"^\s{0,3}(`{3,}|~{3,})(.*)$")
BINDING_NAME = re.compile(
    r"(?:(?:(?:kafka|rocketmq)_)?topics?(?:_name)?|consumer_groups?|group|"
    r"(?:sql_)?(?:columns?|列)|(?:proto_)?(?:fields?|字段)|"
    r"field_numbers?|字段号|消费组|(?:(?:sql|proto|message)_)?schemas?(?:_version)?)"
)
DECLARATION = re.compile(
    r"^(?:[-*]\s+)?(?:R4\s+)?[\"'`]*(?P<name>[\w -]+?)[\"'`]*\s*[:=：]\s*\S+",
    re.IGNORECASE,
)
JSON_PROPERTY = re.compile(r'(?:^|[{,])\s*"(?P<name>[^"\\]+)"\s*:\s*(?=\S)')
PROTO_NUMBER = re.compile(
    r"\b(?:[\w.]+|map\s*<[^>]+>)\s+\w+\s*=\s*\d+\s*[;\[]"
)
SQL_COLUMN = re.compile(
    r"^\s*[`\"]?\w+[`\"]?\s+(?:BIGINT|INT|INTEGER|SMALLINT|TINYINT|"
    r"VARCHAR|CHAR|TEXT|DECIMAL|NUMERIC|BOOLEAN|BOOL|TIMESTAMP|DATETIME|"
    r"DATE|JSON|BLOB|DOUBLE|FLOAT)\b",
    re.IGNORECASE,
)
CONTRACT_FENCES = {"", "text", "yaml", "yml", "json", "proto", "protobuf", "sql"}


def _clean(text):
    return text.strip().strip("`*").strip()


def _exact_module_path(token):
    """Path only when the WHOLE dotted token names a module, else None."""
    relative = token.replace(".", "/")
    for candidate in (REPOSITORY_ROOT / (relative + ".py"),
                      REPOSITORY_ROOT / relative / "__init__.py"):
        if candidate.is_file():
            return candidate
    return None


def _resolve_module_path(token):
    """Longest dotted prefix that names a real module file, or None."""
    parts = token.split(".")
    for end in range(len(parts), 0, -1):
        relative = "/".join(parts[:end])
        for candidate in (REPOSITORY_ROOT / (relative + ".py"),
                          REPOSITORY_ROOT / relative / "__init__.py"):
            if candidate.is_file():
                return candidate
    return None


def _module_test_names(token):
    """`def test_*` names in the module named by a dotted token; None if absent."""
    path = _resolve_module_path(token)
    if path is None:
        return None
    try:
        return set(TEST_DEFINITION.findall(path.read_text(encoding="utf-8")))
    except (OSError, UnicodeError):
        return None


CLASS_DECLARATION = re.compile(r"^[ \t]*class[ \t]+([A-Za-z_][A-Za-z0-9_]*)")


def _module_class_methods(token):
    """Map class name -> `def test_*` names defined in its body; None if absent.

    A light indentation scan is enough to bind `module.Class.method` citations;
    it is a static definition check, not an execution proof.
    """
    path = _resolve_module_path(token)
    if path is None:
        return None
    try:
        lines = path.read_text(encoding="utf-8").splitlines()
    except (OSError, UnicodeError):
        return None
    classes, current = {}, None
    for line in lines:
        match = CLASS_DECLARATION.match(line)
        if match:
            current = match.group(1)
            classes.setdefault(current, set())
            continue
        if current is not None and line.strip() and not line[0].isspace():
            current = None  # Back at top level: the class body ended.
            continue
        if current is not None:
            method = TEST_DEFINITION.match(line)
            if method:
                classes[current].add(method.group(1))
    return classes


def _citation_parts(token):
    """Split `module[.Class].method` into (module, class_or_None, method).

    The longest dotted prefix naming a real module wins, so the remainder is a
    selector: `Class.method`, bare `method`, or a nested `Outer.Inner.method`.
    """
    parts = token.split(".")
    for end in range(len(parts), 0, -1):
        module = ".".join(parts[:end])
        if _exact_module_path(module) is None:
            continue
        rest = parts[end:]
        if not rest:
            return module, None, None
        if len(rest) == 1:
            return module, None, rest[0]
        return module, ".".join(rest[:-1]), rest[-1]
    return None, None, None


def _ownership_citation(cell):
    """Return (module_token_or_None, cited test names) for one ownership cell.

    A `python3 -m unittest <dotted>` token supplies both the module and the
    selector; module path segments that merely start with `test_` are not
    citations. A cell with no command (e.g. "same unittest module") returns no
    module and its bare test names, so the caller can inherit the table module.
    """
    match = UNITTEST_MODULE.search(cell)
    if not match:
        return None, OWNERSHIP_TEST_NAME.findall(cell)
    token = match.group(1)
    return token, OWNERSHIP_TEST_NAME.findall(cell.replace(token, " ", 1))


def _selector_errors(module_token, token):
    """Validate a `module[.Class].method` selector; return unresolved names."""
    module, class_name, method = _citation_parts(token)
    if module is None:
        return [token]
    if method is None:
        return []
    if class_name is None:
        defined = _module_test_names(module)
        if defined is None:
            return [token]
        return [] if method in defined else [token]
    classes = _module_class_methods(module)
    if classes is None:
        return [token]
    if class_name not in classes:
        return [class_name]
    return [] if method in classes[class_name] else [method]


def _unresolved_ownership_tests(cell, inherited_module):
    """Cited `test_*` names must be real defs in the cited/inherited module.

    Both the `python3 -m unittest module[.Class].method` selector and any bare
    `test_*` name in the cell are resolved; `Class.method` requires the class
    attribute and a real `def test_...` method on it.
    """
    module, names = _ownership_citation(cell)
    unresolved = []
    if module is not None:
        unresolved.extend(_selector_errors(module, module))
    module = module or inherited_module
    if not names or module is None:
        return unresolved
    defined = _module_test_names(module)
    if defined is None:
        return unresolved + list(names)
    return unresolved + [name for name in names if name not in defined]



def _binding_name(name):
    """One normalized vocabulary for declaration keys and table headers."""
    normalized = re.sub(r"[\s-]+", "_", _clean(name).strip("\"'").lower())
    if normalized.startswith("r4_"):
        normalized = normalized[3:]
    return BINDING_NAME.fullmatch(normalized) is not None


def _lines(text):
    """Yield line number, text, language (None outside fenced examples)."""
    fence = None
    language = None
    for number, line in enumerate(text.splitlines(), 1):
        match = FENCE.match(line)
        if fence is None and match:
            fence = match.group(1)
            language = match.group(2).strip().split(" ", 1)[0].lower()
            continue
        if fence is not None and match:
            closing = match.group(1)
            if (closing[0] == fence[0] and len(closing) >= len(fence)
                    and not match.group(2).strip()):
                fence = None
                language = None
                continue
        yield number, line, language if fence is not None else None


def _cells(line):
    body = line.strip()
    if not re.search(r"(?<!\\)\|", body):
        return None
    if body.startswith("|"):
        body = body[1:]
    if body.endswith("|") and not body.endswith("\\|"):
        body = body[:-1]
    return [_clean(cell) for cell in re.split(r"(?<!\\)\|", body)]


def _separator(cells):
    return cells is not None and all(re.fullmatch(r":?-{3,}:?", cell) for cell in cells)


def _document_errors(path, text):
    errors = []

    def error(number, message):
        location = f"{path}:{number}" if number else str(path)
        errors.append(f"{location}: {message}")

    lines = list(_lines(text))
    headings = []
    for index, (number, line, language) in enumerate(lines):
        match = HEADING.match(line) if language is None else None
        if match:
            headings.append((index, number, len(match.group(1)), _clean(match.group(2))))

    required_sections = REQUIRED_SECTIONS
    if path.name == "R4-rocketmq-merge-gate.md":
        required_sections += R4_GATE_SECTIONS
    for required in required_sections:
        matches = [heading for heading in headings if heading[3] == required]
        if not matches:
            error(None, f"missing required section: {required}")
        for index, number, level, _ in matches:
            end = next((h[0] for h in headings if h[0] > index and h[2] <= level), len(lines))
            if not any(line.strip() for _, line, _ in lines[index + 1:end]):
                error(number, f"empty required section: {required}")
            if path.name == "R4-rocketmq-merge-gate.md":
                # Exclude nested headings, fenced examples and HTML comments.
                body = [line for _, line, language in lines[index + 1:end]
                        if language is None and not HEADING.match(line)]
                visible = re.sub(r"<!--[\s\S]*?-->", "", "\n".join(body))
                items = visible.splitlines()
                for requirement, tokens in R4_PROOF_REQUIREMENTS.get(required, ()):
                    if not any(all(token in item for token in tokens) for item in items):
                        error(number, f"{required}: missing local proof requirement {requirement}")

    outside = [(number, line) for number, line, language in lines if language is None]
    has_status = any(
        re.match(r"(?:PLAN\s+STATUS|STATUS|状态)\s*[:：]\s*\S+",
                 _clean(line.lstrip().lstrip("> ")), re.IGNORECASE)
        or re.match(r"^\s*[-*]\s+\[[ xX]\]\s+\S+", line)
        for _, line in outside
    )
    if not has_status:
        error(None, "missing nonempty status field (状态/Status/PLAN STATUS or task checkbox)")

    # A prose `PLAN STATUS: POST-R4 TEMPLATE` marker (no ```post-r4-plan fence)
    # still means deferred bindings. Whenever it appears, apply the same
    # fail-closed template rules; and the three later plans that rely on it must
    # keep exactly one marker, so deleting the line cannot silently unlock them.
    # A document is only exempt once it ACTUALLY carries a ledger: a bare
    # POST-R4 MATERIALIZED status in prose is not materialization.
    prose = [line for _, line, language in lines if language is None]
    has_ledger = any(language == "post-r4-plan" for _, _, language in lines)
    materialized = has_ledger and any(
        re.match(r"^\s*>?\s*\*{0,2}PLAN\s+STATUS\s*[:：]\s*POST-R4\s+MATERIALIZED", line, re.IGNORECASE)
        for line in prose)
    markers = [line for line in prose
               if re.match(r"^\s*>?\s*\*{0,2}PLAN\s+STATUS\s*[:：]\s*POST-R4\s+TEMPLATE",
                           line, re.IGNORECASE)]
    if path.name in PROSE_TEMPLATE_PLANS and not materialized and len(markers) != 1:
        error(None, "prose plan requires one PLAN STATUS: POST-R4 TEMPLATE field")
    if markers:
        try:
            try:
                from tools.verify import post_r4_plan_materializer as binder
            except ModuleNotFoundError:
                import post_r4_plan_materializer as binder
            for message in binder.template_status_errors(path, text):
                error(None, message)
        except ValueError as exc:
            error(None, str(exc))

    tables = []
    index = 0
    while index < len(outside):
        number, line = outside[index]
        headers = _cells(line)
        separator = _cells(outside[index + 1][1]) if index + 1 < len(outside) else None
        # Optional-pipe syntax is a table only with an adjacent separator.
        # Leading-pipe candidates still report malformed/missing separators.
        if headers is None or (not line.lstrip().startswith("|") and not _separator(separator)):
            index += 1
            continue
        rows = []
        while index < len(outside) and _cells(outside[index][1]) is not None:
            row_number, row_text = outside[index]
            rows.append((row_number, _cells(row_text), row_text))
            index += 1
        tables.append((number, headers, rows[2:]))
        if any(not cell for cell in headers):
            error(number, "table header contains an empty column")
        if (len(rows) < 2 or len(rows[1][1]) != len(headers)
                or not _separator(rows[1][1])):
            error(number, "table requires a matching Markdown separator row")
        for row_number, cells, row_text in rows[2:]:
            if len(cells) != len(headers):
                error(row_number, f"table row has {len(cells)} columns; expected {len(headers)}")
            binding = any(
                _binding_name(header)
                and position < len(cells) and cells[position]
                for position, header in enumerate(headers)
            )
            if binding and BINDING_MARKER not in row_text:
                error(row_number, f"R4 binding table row requires {BINDING_MARKER}: {' | '.join(cells)}")

    for index, number, level, title in headings:
        if title != "Review Focus Ownership":
            continue
        end_number = next((h[1] for h in headings if h[0] > index and h[2] <= level), float("inf"))
        owned = [(headers, rows) for start, headers, rows in tables
                 if number < start < end_number]
        if not owned:
            error(number, "Review Focus Ownership requires a table")
            continue
        columns = OWNERSHIP_COLUMNS
        if any(language == "post-r4-plan" for _, _, language in lines):
            columns = ("focus_case", "task", "exact_test_path", "exact_test_name", "command")
        matching = [(headers, rows) for headers, rows in owned
                    if all(column in headers for column in columns)]
        if not matching:
            error(number, "Review Focus Ownership table requires columns: " + " | ".join(columns))
        for headers, rows in matching:
            if not rows:
                error(number, "Review Focus Ownership table requires data rows")
            inherited_module = None
            for row_number, cells, _ in rows:
                for column in columns:
                    position = headers.index(column)
                    if position >= len(cells) or not cells[position]:
                        error(row_number, f"Review Focus Ownership row requires nonempty {column}")
                # The prose ownership table cites test names; each must resolve
                # to a real def in the module named by the same cell's command or
                # by "same unittest module" inherited from the previous row.
                if (path.name in OWNERSHIP_TESTS_MUST_EXIST
                        and columns == OWNERSHIP_COLUMNS and len(cells) == len(headers)):
                    cited = cells[headers.index("Exact test/command")]
                    modules = UNITTEST_MODULE.findall(cited)
                    if modules:
                        inherited_module = modules[0]
                    for missing in _unresolved_ownership_tests(cited, inherited_module):
                        error(row_number, f"Exact test/command cites no real test definition: {missing}")

    for number, line, language in lines:
        if language is not None and language not in CONTRACT_FENCES:
            continue
        candidate = _clean(line)
        declaration = DECLARATION.match(candidate)
        concrete = (declaration is not None and _binding_name(declaration.group("name")))
        if language == "json":
            concrete = concrete or any(_binding_name(match.group("name"))
                                       for match in JSON_PROPERTY.finditer(candidate))
        concrete = concrete or PROTO_NUMBER.search(candidate)
        if language == "sql":
            concrete = concrete or SQL_COLUMN.match(candidate)
        if concrete and BINDING_MARKER not in line:
            error(number, f"R4 declaration requires {BINDING_MARKER}: {line.strip()}")
    return errors


def _migration_document_errors(path, text):
    """Task 3 contracts; paths are relative to this validator's repository.

    A target may be a future, approved directory; a current asset must exist.
    Only unfenced, uncommented checklist items and actual Asset Matrix tables
    count. This remains a structure gate, not a build/runtime acceptance gate.
    """
    if path.name not in ("existing-assets-preservation.md", "path-move-checklist.md"):
        return []
    errors = []

    def error(number, message):
        location = f"{path}:{number}" if number else str(path)
        errors.append(f"{location}: {message}")

    # Preserve line numbers while preventing commented-out contracts counting.
    visible = re.sub(r"<!--[\s\S]*?-->", lambda match: "\n" * match.group().count("\n"), text)
    lines = list(_lines(visible))

    def section(title):
        for index, (number, line, language) in enumerate(lines):
            heading = HEADING.match(line) if language is None else None
            if heading and _clean(heading.group(2)) == title:
                level = len(heading.group(1))
                end = len(lines)
                for following in range(index + 1, len(lines)):
                    _, candidate, lang = lines[following]
                    next_heading = HEADING.match(candidate) if lang is None else None
                    if next_heading and len(next_heading.group(1)) <= level:
                        end = following
                        break
                return lines[index + 1:end]
        error(None, f"missing required section: {title}")
        return []

    if path.name == "path-move-checklist.md":
        for title, requirements in MOVE_CHECKLIST_REQUIREMENTS.items():
            items = [line for _, line, language in section(title)
                     if language is None and re.match(r"^\s*[-*]\s+\[[ xX]\]\s+", line)]
            for requirement, tokens in requirements:
                if not any(all(token in item for token in tokens) for item in items):
                    error(None, f"{title}: missing per-move requirement {requirement}")
        return errors

    def relative_path(value):
        parts = value.split("/")
        return (bool(value) and not Path(value).is_absolute()
                and all(part not in ("", ".", "..") for part in parts)
                and not any(char in value for char in ("\\", "*", "<", ">", "{", "}")))

    seen = set()
    matrix = section("Asset Matrix")
    index = 0
    matching_tables = 0
    while index + 1 < len(matrix):
        number, line, language = matrix[index]
        headers = _cells(line) if language is None else None
        _, separator_line, separator_language = matrix[index + 1]
        if (not headers or not any(column in headers for column in ASSET_COLUMNS)
                or separator_language is not None or not _separator(_cells(separator_line))):
            index += 1
            continue
        matching_tables += 1
        missing = [column for column in ASSET_COLUMNS if column not in headers]
        if missing:
            error(number, "asset matrix requires columns: " + " | ".join(missing))
        if len(set(headers)) != len(headers):
            error(number, "asset matrix requires unique columns")
        index += 2
        row_count = 0
        while index < len(matrix):
            row_number, row_text, row_language = matrix[index]
            cells = _cells(row_text) if row_language is None else None
            if cells is None:
                break
            index += 1
            row_count += 1
            values = {}
            for column in ASSET_COLUMNS:
                if column not in headers:
                    continue
                position = headers.index(column)
                value = cells[position] if position < len(cells) else ""
                values[column] = value
                if not value:
                    error(row_number, f"asset matrix row requires nonempty {column}")
            current = values.get("current_path", "")
            classification = values.get("classification", "")
            target = values.get("target_path", "")
            if classification not in ASSET_CLASSIFICATIONS:
                error(row_number, f"asset matrix invalid classification: {classification}")
            if current:
                if current in seen:
                    error(row_number, f"asset matrix duplicate current_path: {current}")
                seen.add(current)
                if not relative_path(current):
                    error(row_number, f"asset matrix current_path must be repository-relative: {current}")
                elif not (REPOSITORY_ROOT / current).exists():
                    # A move that has already been executed leaves the old path
                    # gone and the target in place. That is a true statement
                    # about the repository, not a missing asset: accept it only
                    # when the declared target actually exists, so a typo or a
                    # half-done move is still an error.
                    if not (classification == "move" and target
                            and (REPOSITORY_ROOT / target).exists()):
                        error(row_number, f"asset matrix current_path does not exist: {current}")
            if target and not relative_path(target):
                error(row_number, f"asset matrix target_path must be repository-relative: {target}")
            if any(current == root or current.startswith(root + "/")
                   for root in PRESERVED_ASSET_ROOTS):
                if classification != "retain" or target != current:
                    error(row_number, f"asset matrix protected asset must retain its current_path: {current}")
            if target and current and target != current:
                if current in ("services/mall-bff", "services/mall-goods", "services/mall-order"):
                    trigger = values.get("move_trigger", "")
                    if not all(token in trigger for token in ("旧 Go 商城只有 Java 验收通过后才移动", "切流")):
                        error(row_number, f"asset matrix move requires Java acceptance and traffic switch: {current}")
                updates = values.get("compatibility_updates", "")
                for category in MOVE_UPDATES:
                    if category not in updates:
                        error(row_number, f"asset matrix move requires compatibility_updates {category}: {current}")
        if not row_count:
            error(number, "asset matrix requires data rows")
    if not matching_tables:
        error(None, "asset matrix requires a Markdown table with all six columns")
    for current in (*EXISTING_ASSET_PATHS, "docs/ai-gateway"):
        if current not in seen:
            error(None, f"asset matrix missing current_path: {current}")
    return errors


def _domain_document_errors(path, text):
    """Task 4 local requirements and populated authority/transition tables.

    This cannot prove business correctness. Ignore examples/comments and reject
    missing cells/roles/identifiers rather than accepting document-wide keywords.
    """
    if path.name not in DOMAIN_REQUIREMENTS:
        return []
    errors = []

    def error(number, message):
        location = f"{path}:{number}" if number else str(path)
        errors.append(f"{location}: {message}")

    visible = re.sub(r"<!--[\s\S]*?-->", lambda match: "\n" * match.group().count("\n"), text)
    lines = list(_lines(visible))

    def section(title):
        for index, (number, line, language) in enumerate(lines):
            heading = HEADING.match(line) if language is None else None
            if heading and _clean(heading.group(2)) == title:
                level = len(heading.group(1))
                end = next((following for following in range(index + 1, len(lines))
                            if lines[following][2] is None and HEADING.match(lines[following][1])
                            and len(HEADING.match(lines[following][1]).group(1)) <= level), len(lines))
                return [(n, content) for n, content, lang in lines[index + 1:end]
                        if lang is None and not HEADING.match(content)]
        error(None, f"missing required section: {title}")
        return []

    for title, tokens in DOMAIN_REQUIREMENTS[path.name].items():
        body = "\n".join(line for _, line in section(title))
        for token in tokens:
            if token not in body:
                error(None, f"{title}: missing domain requirement {token}")

    # Normative blocks are the sole polarity authority. Prose outside them is
    # explanatory and is never parsed for negation, revocation or contradiction.
    for number, message in _normative_block_errors(path, visible):
        error(number, message)

    def table(title, columns):
        body = section(title)
        rows = []
        matching = 0
        index = 0
        while index + 1 < len(body):
            number, line = body[index]
            headers = _cells(line)
            if headers is None or not _separator(_cells(body[index + 1][1])):
                index += 1
                continue
            if not all(column in headers for column in columns):
                error(number, f"{title}: requires columns: {' | '.join(columns)}")
                index += 2
                continue
            matching += 1
            if len(set(headers)) != len(headers):
                error(number, f"{title}: requires unique columns")
            index += 2
            while index < len(body):
                row_number, row_line = body[index]
                cells = _cells(row_line)
                if cells is None:
                    break
                index += 1
                values = {column: cells[headers.index(column)] if headers.index(column) < len(cells) else ""
                          for column in columns}
                for column, value in values.items():
                    if not value:
                        error(row_number, f"{title}: requires nonempty {column}")
                rows.append((row_number, values))
        if not matching or not rows:
            error(None, f"{title}: requires populated Markdown table")
        return rows

    if path.name == "identity-workspace-model.md":
        rows = table("Stable identifiers", ("Identifier", "Meaning", "Authority"))
        for identifier in STABLE_IDENTIFIERS:
            found = [values for _, values in rows if values["Identifier"] == identifier]
            if len(found) != 1:
                error(None, f"Stable identifiers: requires exactly one definition of {identifier}")
    elif path.name == "state-machines.md":
        for machine in STATE_MACHINE_NAMES:
            rows = table(machine, TRANSITION_COLUMNS)
            if len(rows) < 2:
                error(None, f"{machine}: requires at least two transitions")
            if not any(values["Terminal"] == "YES" for _, values in rows):
                error(None, f"{machine}: requires terminal transition")
            for command in REQUIRED_MACHINE_COMMANDS[machine]:
                if not any(values["Command"] == command for _, values in rows):
                    error(None, f"{machine}: missing required transition {command}")
            body = "\n".join(line for _, line in section(machine))
            declaration = re.search(r"状态：([^；。\n]+)；终态：([^。\n]+)", body)
            active = set(re.findall(r"`([A-Z_]+)`", declaration.group(1))) if declaration else set()
            terminal = set(re.findall(r"`([A-Z_]+)`", declaration.group(2))) if declaration else set()
            if not active or not terminal or active & terminal:
                error(None, f"{machine}: requires disjoint declared states and terminal states")
            for number, values in rows:
                if values["Terminal"] not in ("YES", "NO"):
                    error(number, f"{machine}: Terminal must be YES or NO")
                prior = set(re.findall(r"[A-Z_]+|∅", values["Prior state"]))
                following = set(re.findall(r"[A-Z_]+|∅", values["Next state"]))
                if not prior or not following or (prior - {"∅"}) - (active | terminal) or following - (active | terminal):
                    error(number, f"{machine}: undeclared state in prior/next state")
                if following and not ((values["Terminal"] == "YES" and following <= terminal)
                                      or (values["Terminal"] == "NO" and following <= active)):
                    error(number, f"{machine}: terminal consistency mismatch with declared next states")
                retention_cleanup = (machine == "Conversation" and values["Command"] == "PurgeConversationContent"
                                     and prior == {"CLOSED"} and following == {"PURGED"})
                if prior & terminal and not (retention_cleanup or ((following == prior) and prior <= terminal)):
                    error(number, f"{machine}: terminal consistency forbids revival or changed terminal state")
                command = values["Command"]
                if machine == "Fulfillment" and command == "ConfirmAIDelivery":
                    if ("只确认未取消单位" not in values["Guard"] or following != {"EXECUTING"}
                            or values["Terminal"] != "NO"):
                        error(number, "AI group semantics: confirm only uncancelled units, not group completion")
                if machine == "Fulfillment" and command == "FinalizeAIGroup":
                    if ("全部未取消单位已确认交付且取消单位有耐久取消结果" not in values["Guard"]
                            or "无未决/未知单位" not in values["Guard"]
                            or "取消单位绝不授予权益" not in values["Compensation/reconciliation"]
                            or following != {"DELIVERED"} or values["Terminal"] != "YES"):
                        error(number, "AI group semantics: require durable cancelled/delivered unit completion")
                if machine == "Payment" and command == "ReconcileContradictorySuccess":
                    if ("异常尝试自身未关联有效履约；不受其他尝试已成功/已履约影响" not in values["Guard"]
                            or "无已履约有效支付" in values["Guard"]
                            or "仅退款该异常尝试的额外扣款" not in values["Compensation/reconciliation"]
                            or "不影响有效尝试 B 的支付/履约" not in values["Compensation/reconciliation"]):
                        error(number, "anomalous payment semantics: scope reconciliation to anomalous attempt")
            if machine == "Fulfillment" and not any(v["Command"] == "FinalizeAIGroup" for _, v in rows):
                error(None, "AI group semantics: requires FinalizeAIGroup transition")
    elif path.name == "authorization-matrix.md":
        rows = table("Authorization matrix", AUTH_COLUMNS)
        for role in AUTH_ROLES:
            if not any(values["Role"] == role for _, values in rows):
                error(None, f"Authorization matrix: missing role {role}")
        for number, values in rows:
            source = values["Authoritative query source"]
            if (not re.search(r"\b(?:Core|Trade|Review|Messaging|Billing|Keycloak)\b", source)
                    or re.search(r"客户端|请求体|client[- ]?body|request\s*body|HTTP\s*Header|URL\s*query|LLM\s*意图", source, re.IGNORECASE)):
                error(number, "Authorization matrix: authoritative source must be a domain/verified identity authority, not client-supplied identity")
    return errors


def _manifest_schema_errors(path, text):
    """Check the frozen manifest schema contract, not arbitrary JSON instances.

    This is an offline stdlib structure check, not a general JSON Schema engine.
    A final manifest needs a draft-2020-12 validator and evidence review later.
    """
    errors = []

    def error(location, message):
        errors.append(f"{path}:{location}: {message}")

    try:
        schema = json.loads(text)
    except (ValueError, RecursionError) as exc:
        return [f"{path}: cannot read manifest JSON Schema: {exc}"]
    if not isinstance(schema, dict):
        return [f"{path}: manifest JSON Schema must be an object"]
    if schema.get("$schema") != "https://json-schema.org/draft/2020-12/schema":
        error("$schema", "manifest requires draft 2020-12")
    properties = schema.get("properties")
    required = schema.get("required")
    if (not isinstance(properties, dict) or set(properties) != set(MANIFEST_TYPES)
            or not isinstance(required, list)
            or any(not isinstance(item, str) for item in required)
            or set(required) != set(MANIFEST_TYPES) or len(required) != len(MANIFEST_TYPES)):
        error("$", "manifest requires exactly the twelve R4FreezeManifest fields")
    if schema.get("type") != "object" or schema.get("additionalProperties") is not False:
        error("$", "manifest must be a closed object")

    def walk(node, location):
        if isinstance(node, dict):
            for key in ("default", "examples", "const", "$ref"):
                if key in node:
                    error(location, f"manifest schema must not prefill or bypass with {key}")
            kind = node.get("type")
            minimum = {"string": "minLength", "array": "minItems", "object": "minProperties"}.get(
                kind if isinstance(kind, str) else None)
            if minimum:
                value = node.get(minimum)
                if type(value) is not int or value < 1:
                    error(location, f"manifest {kind} requires positive {minimum}")
            if kind == "string":
                pattern = node.get("pattern")
                try:
                    regex = re.compile(pattern) if isinstance(pattern, str) else None
                    if regex is None or any(regex.search(blank) for blank in ("", " ", "\t", "\n")):
                        error(location, "manifest string pattern must reject blank values")
                except re.error:
                    error(location, "invalid manifest string pattern")
            if kind == "array" and not isinstance(node.get("items"), dict):
                error(location, "manifest array requires a nonempty item contract")
            if kind == "object":
                props = node.get("properties")
                if isinstance(props, dict):
                    keys = node.get("required")
                    if (not isinstance(keys, list) or any(not isinstance(key, str) for key in keys)
                            or set(keys) != set(props) or node.get("additionalProperties") is not False):
                        error(location, "manifest object requires every property and closed layout")
                elif (not isinstance(node.get("propertyNames"), dict)
                      or not isinstance(node.get("additionalProperties"), dict)):
                    error(location, "manifest map requires nonblank keys and value contracts")
            for key, value in node.items():
                walk(value, location + "." + key)
        elif isinstance(node, list):
            for index, value in enumerate(node):
                walk(value, f"{location}[{index}]")

    walk(schema, "$")
    if isinstance(properties, dict):
        for field, kind in MANIFEST_TYPES.items():
            rule = properties.get(field)
            if not isinstance(rule, dict) or rule.get("type") != kind:
                error(field, f"manifest field requires type {kind}")

        def typed_rule(rule, location, expected):
            if not isinstance(rule, dict) or rule.get("type") != expected:
                error(location, f"manifest nested contract requires type {expected}")
                return {}
            return rule

        for field, kind in MANIFEST_TYPES.items():
            if kind == "array" and field != "test_results":
                rule = properties.get(field, {})
                typed_rule(rule.get("items") if isinstance(rule, dict) else None,
                           f"$.properties.{field}.items", "string")
        images = properties.get("docker_image_digests", {})
        for key in ("propertyNames", "additionalProperties"):
            typed_rule(images.get(key) if isinstance(images, dict) else None,
                       "$.properties.docker_image_digests." + key, "string")

        results = properties.get("test_results", {})
        record = typed_rule(results.get("items") if isinstance(results, dict) else None,
                            "$.properties.test_results.items", "object")
        result_types = {"command": "string", "exit_code": ["integer", "null"],
                        "status": "string", "evidence_paths": "array", "unverified": "array"}
        fields = record.get("properties", {})
        required = record.get("required", [])
        for field, expected in result_types.items():
            location = "$.properties.test_results.items.properties." + field
            if (not isinstance(required, list) or field not in required
                    or not isinstance(fields, dict) or field not in fields):
                error(location, f"manifest result requires field {field} in properties and required")
            rule = typed_rule(fields.get(field) if isinstance(fields, dict) else None,
                              location, expected)
            if expected == "array":
                typed_rule(rule.get("items"), location + ".items", "string")
    return errors


# Task 5 review contracts: formats are dispatched explicitly, never blanket
# exempted from the existing Markdown/R4 gates. JSON-compatible YAML is used
# for binding examples, keeping parsing offline and stdlib-only.
CONTRACT_NAMES = (
    "README.md", "principal-context.proto.txt", "commerce-boundaries.proto.txt",
    "async-envelope.schema.json", "bindings.kafka.yaml.example", "bindings.rocketmq.yaml.example",
)
DOMAIN_OWNERS = (
    "ai/billing", "commerce/trade", "commerce/inventory", "commerce/marketing",
    "commerce/review", "commerce/messaging",
)
# Review semantics, not frozen on-wire names. This closed catalog guards the
# distinction between commands and facts, including the seckill handoff.
ASYNC_CATALOG = {
    "AICreditGranted": ("ai/billing", "fact", ("workspace_id", "merchant_order_id", "fulfillment_group_id", "orderNo:lineNo")),
    "AISubscriptionActivated": ("ai/billing", "fact", ("workspace_id", "merchant_order_id", "fulfillment_group_id", "orderNo:lineNo")),
    "CreateOrderForSeckillReservation": ("commerce/trade", "command", ("allocation_id", "reservation_id")),
    "CheckoutConfirmed": ("commerce/trade", "fact", ("checkout_id", "merchant_order_id")),
    "PaymentSucceeded": ("commerce/trade", "fact", ("checkout_id", "payment_attempt_id")),
    "ExecuteAIFulfillment": ("commerce/trade", "command", ("merchant_order_id", "fulfillment_group_id", "orderNo:lineNo")),
    "CheckPaymentDeadline": ("commerce/trade", "wakeup", ("checkout_id",)),
    "SubmitRefund": ("commerce/trade", "command", ("refund_id", "merchant_order_id", "lineNo")),
    "CheckAfterSaleDeadline": ("commerce/trade", "wakeup", ("refund_id",)),
    "RefundSucceeded": ("commerce/trade", "fact", ("refund_id", "merchant_order_id", "lineNo")),
    "SeckillReservationAccepted": ("commerce/inventory", "fact", ("allocation_id", "reservation_id")),
    "ReleaseSeckillReservation": ("commerce/inventory", "command", ("allocation_id", "reservation_id")),
    "CouponClaimed": ("commerce/marketing", "fact", ("subject_id", "coupon_instance_id")),
    "CheckCouponExpiry": ("commerce/marketing", "wakeup", ("coupon_instance_id",)),
    "CheckCouponLockDeadline": ("commerce/marketing", "wakeup", ("coupon_instance_id", "checkout_id")),
    "CompensateCouponAfterRefund": ("commerce/marketing", "command", ("refund_id", "coupon_instance_id")),
    "ReviewSubmitted": ("commerce/review", "fact", ("review_id", "merchant_order_id", "lineNo")),
    "ConversationDraftCreated": ("commerce/messaging", "fact", ("conversation_id", "shop_id")),
    "ConversationOpened": ("commerce/messaging", "behavior", ("conversation_id",)),
}
TRANSPORT_KEY = re.compile(
    r"(?:(?:kafka|rocketmq|broker)_)?(?:topics?(?:_name)?|tags?|"
    r"consumer_groups?|group|groups|retention(?:_\w+)?|partition_keys?|partition_key|"
    r"partitionKey|consumerGroup|retentionMs)", re.IGNORECASE)
TOOL_PAIRS = ("CartMutation", "ClaimCoupon", "CreateConversationDraft", "RequestAfterSale")
PRINCIPAL_MESSAGES = ("KeycloakSubject", "ServicePrincipal", "DelegatedUserContext", "AIWorkspaceContext", "PrincipalContext")
BOUNDARY_RPCS = (
    "AllocateInventoryToSeckill", "ReserveSeckill", "CreateOrderForSeckillReservation",
    "QueryOrderForReservation", "ReleaseSeckillReservation", "ConfirmCheckout",
    "FulfillAICredit", "FulfillAISubscription", "QueryAIFulfillment",
    "CheckAIReversalEligibility", "ReverseAIEntitlement", "QueryAIReversal",
    "IssueTokenAfterExplicitUserConfirmation",
) + tuple(prefix + tool for tool in TOOL_PAIRS for prefix in ("Preview", "Confirm"))
PRINCIPAL_FIELDS = {
    "KeycloakSubject": ("issuer", "subject_id", "audience", "expires_at", "platform_roles"),
    "ServicePrincipal": ("issuer", "service_subject_id", "audience", "rpc_capabilities", "expires_at"),
    "DelegatedUserContext": ("subject", "object_scope", "audience", "expires_at", "delegation_reference"),
    "AIWorkspaceContext": ("workspace_id", "workspace_kind", "membership_or_beneficiary_reference", "authority_version", "capabilities"),
    "PrincipalContext": ("caller", "delegated_user", "ai_workspace", "request_id", "traceparent", "deadline"),
}
COMMERCE_FIELDS = {
    "CommandGuard": ("business_id", "idempotency_key", "normalized_command_hash", "expected_version", "deadline"),
    "BusinessResult": ("business_id", "idempotency_key", "outcome", "authority_version", "durable_result_reference"),
    "InventoryAllocationRequest": ("guard", "allocation_id", "activity_id", "sku_id", "shop_id", "quantity", "activity_policy_version"),
    "SeckillReserveRequest": ("guard", "allocation_id", "activity_id", "buyer_subject_id", "quantity", "quote_version"),
    "SeckillReservationResult": ("result", "allocation_id", "reservation_id", "quantity", "reservation_version", "quote_snapshot_reference", "payment_deadline"),
    "OrderForReservationRequest": ("guard", "allocation_id", "reservation_id", "reservation_version", "quote_snapshot_reference", "payment_deadline"),
    "OrderForReservationResult": ("result", "reservation_id", "checkout_id", "merchant_order_ids"),
    "ReservationQuery": ("allocation_id", "reservation_id"),
    "ReservationReleaseRequest": ("guard", "allocation_id", "reservation_id", "trade_terminal_evidence_reference", "release_reason"),
    "CheckoutLineSnapshot": ("merchant_order_id", "merchant_id", "shop_id", "line_no", "sku_id", "quantity", "fulfillment_group_id", "fulfillment_kind", "product_snapshot_reference", "price_version", "amount_allocation_version", "paid_amount_rmb_minor", "discount_rmb_minor", "shipping_rmb_minor", "billing_beneficiary_snapshot_reference"),
    "CheckoutConfirmRequest": ("guard", "checkout_id", "quote_version", "quote_snapshot_reference", "payment_deadline"),
    "CheckoutResult": ("result", "checkout_id", "buyer_subject_id", "lines", "payable_rmb_minor"),
    "AIFulfillmentRequest": ("guard", "merchant_order_id", "fulfillment_group_id", "order_no", "line_no", "workspace_id", "beneficiary_snapshot_reference", "entitlement_plan_snapshot_reference", "paid_evidence_reference", "uncancelled_units_reference"),
    "AIFulfillmentQuery": ("order_no", "line_no", "idempotency_key"),
    "AIReversalRequest": ("guard", "refund_id", "order_no", "line_no", "quantity", "beneficiary_snapshot_reference", "refund_rule_snapshot_reference"),
    "CartMutationIntent": ("sku_id", "desired_quantity"),
    "ClaimCouponIntent": ("coupon_template_id",),
    "CreateConversationDraftIntent": ("shop_id",),
    "RequestAfterSaleIntent": ("merchant_order_id", "line_no", "quantity", "request_kind", "reason"),
    "ToolPreview": ("tool", "normalized_intent", "object_reference", "command_hash", "object_version", "expires_at", "confirmation_challenge_reference"),
    "ExplicitUserConfirmation": ("confirmation_challenge_reference", "authenticated_user_confirmation_reference"),
    "ConfirmationTokenResult": ("confirmation_token",),
    "ConfirmToolRequest": ("tool", "normalized_intent", "confirmation_token", "idempotency_key"),
}
# Field presence alone cannot prove a guard/context/snapshot reference. Store
# (qualifier, type) for every parsed field and enforce the reviewed signatures
# of critical references at the message that owns them. Unqualified means a
# required semantic reference in this review grammar, not proto3 runtime proof.
CRITICAL_FIELD_SIGNATURES = {
    "DelegatedUserContext": {"subject": ("", "KeycloakSubject")},
    "PrincipalContext": {
        "caller": ("", "ServicePrincipal"),
        "delegated_user": ("optional", "DelegatedUserContext"),
        "ai_workspace": ("optional", "AIWorkspaceContext"),
    },
    "CheckoutResult": {"lines": ("repeated", "CheckoutLineSnapshot")},
}
for _message in ("InventoryAllocationRequest", "SeckillReserveRequest", "OrderForReservationRequest",
                 "ReservationReleaseRequest", "CheckoutConfirmRequest", "AIFulfillmentRequest", "AIReversalRequest"):
    CRITICAL_FIELD_SIGNATURES.setdefault(_message, {})["guard"] = ("", "CommandGuard")
for _message in ("SeckillReservationResult", "OrderForReservationResult", "CheckoutResult"):
    CRITICAL_FIELD_SIGNATURES.setdefault(_message, {})["result"] = ("", "BusinessResult")
RPC_SIGNATURES = {
    "AllocateInventoryToSeckill": ("InventoryAllocationRequest", "BusinessResult"),
    "ReserveSeckill": ("SeckillReserveRequest", "SeckillReservationResult"),
    "CreateOrderForSeckillReservation": ("OrderForReservationRequest", "OrderForReservationResult"),
    "QueryOrderForReservation": ("ReservationQuery", "OrderForReservationResult"),
    "ReleaseSeckillReservation": ("ReservationReleaseRequest", "BusinessResult"),
    "QuerySeckillReservation": ("ReservationQuery", "SeckillReservationResult"),
    "ConfirmCheckout": ("CheckoutConfirmRequest", "CheckoutResult"),
    "FulfillAICredit": ("AIFulfillmentRequest", "BusinessResult"),
    "FulfillAISubscription": ("AIFulfillmentRequest", "BusinessResult"),
    "QueryAIFulfillment": ("AIFulfillmentQuery", "BusinessResult"),
    "CheckAIReversalEligibility": ("AIReversalRequest", "BusinessResult"),
    "ReverseAIEntitlement": ("AIReversalRequest", "BusinessResult"),
    "QueryAIReversal": ("AIReversalRequest", "BusinessResult"),
    "IssueTokenAfterExplicitUserConfirmation": ("ExplicitUserConfirmation", "ConfirmationTokenResult"),
}
RPC_SIGNATURES.update({"Preview" + tool: (tool + "Intent", "ToolPreview") for tool in TOOL_PAIRS})
RPC_SIGNATURES.update({"Confirm" + tool: ("ConfirmToolRequest", "BusinessResult") for tool in TOOL_PAIRS})
ENVELOPE_FIELDS = (
    "event_id", "business_id", "idempotency_key", "domain_owner", "kind", "type", "version",
    "occurred_at", "producer", "aggregate_id", "aggregate_version", "payload",
)
CONTEXT_CLASSIFICATIONS = {
    "subject_id": "personal-pseudonymous", "workspace_id": "ai-workspace-reference",
    "session_id": "personal-pseudonymous", "traceparent": "operational-correlation",
    "request_id": "operational-correlation",
}


def _contract_document(path):
    return path.name in CONTRACT_NAMES and (path.name != "README.md" or path.parent.name == "contracts")


def _binding_only_errors(path, text=None, node=None):
    """Reject actual transport keys outside bindings, not prose references."""
    errors = []

    def walk(value, location):
        if isinstance(value, dict):
            for key, child in value.items():
                if TRANSPORT_KEY.fullmatch(key):
                    errors.append(f"{path}:{location}.{key}: binding-only transport declaration")
                walk(child, location + "." + key)
        elif isinstance(value, list):
            for index, child in enumerate(value):
                walk(child, f"{location}[{index}]")

    if node is not None:
        walk(node, "$")
    if text is not None:
        for number, line in enumerate(text.splitlines(), 1):
            candidate = _clean(line)
            declaration = DECLARATION.match(candidate)
            keys = [m.group("name") for m in JSON_PROPERTY.finditer(candidate)]
            if declaration:
                keys.append(declaration.group("name"))
            cells = _cells(line)
            if cells:
                keys.extend(cells)
            if any(TRANSPORT_KEY.fullmatch(re.sub(r"[ -]+", "_", _clean(key))) for key in keys):
                errors.append(f"{path}:{number}: binding-only transport declaration")
    return errors


def _contract_readme_errors(path, text):
    errors = _binding_only_errors(path, text=text)
    visible = re.sub(r"<!--[\s\S]*?-->", "", text)
    errors.extend(f"{path}:{number or ''}: {message}" for number, message in _normative_block_errors(path, visible))
    lines = [(n, line) for n, line, lang in _lines(visible) if lang is None]
    start = next((i for i, (_, line) in enumerate(lines) if line.strip() == "## Async domain catalog"), None)
    if start is None:
        return errors + [f"{path}: missing Async domain catalog"]
    end = next((i for i in range(start + 1, len(lines)) if re.match(r"^## ", lines[i][1])), len(lines))
    body = lines[start + 1:end]
    columns = ("Domain owner", "Contract", "Kind", "Stable business IDs", "Producer → authority/reader")
    found = set()
    index = 0
    while index + 1 < len(body):
        number, line = body[index]
        headers = _cells(line)
        if headers != list(columns) or not _separator(_cells(body[index + 1][1])):
            index += 1
            continue
        index += 2
        while index < len(body):
            number, line = body[index]
            cells = _cells(line)
            if cells is None:
                break
            index += 1
            if len(cells) != len(columns):
                continue  # Retained Markdown gate diagnoses width.
            owner, contract, kind, ids, authority = cells
            expected = ASYNC_CATALOG.get(contract)
            if contract in found:
                errors.append(f"{path}:{number}: duplicate domain contract: {contract}")
            found.add(contract)
            if expected is None:
                errors.append(f"{path}:{number}: unknown domain contract: {contract}")
                continue
            if owner != expected[0]:
                errors.append(f"{path}:{number}: domain owner must be {expected[0]}: {contract}")
            if kind != expected[1]:
                errors.append(f"{path}:{number}: kind must be {expected[1]}: {contract}")
            if tuple(item.strip() for item in ids.split(",")) != expected[2]:
                errors.append(f"{path}:{number}: stable business IDs required: {contract}")
            if not authority:
                errors.append(f"{path}:{number}: domain authority required: {contract}")
    for contract in ASYNC_CATALOG.keys() - found:
        errors.append(f"{path}: missing domain contract {contract} in Async domain catalog")
    tool_start = next((i for i, (_, line) in enumerate(lines) if line.strip() == "## Agent tool pairs"), None)
    tool_end = next((i for i in range((tool_start or 0) + 1, len(lines)) if re.match(r"^## ", lines[i][1])), len(lines))
    tool_rows = [_cells(line) for _, line in lines[(tool_start or 0) + 1:tool_end]] if tool_start is not None else []
    for tool in TOOL_PAIRS:
        if not any(cells and len(cells) == 4 and cells[1:3] == ["Preview" + tool, "Confirm" + tool] for cells in tool_rows):
            errors.append(f"{path}: Agent tool pairs requires Preview/Confirm{tool} in its own table")
    return errors


def _proto_active_text(path, text):
    """Lex comments, not literal spellings; retain source offsets and lines.

    Only NORMAL state can start a comment. Line comments ignore block tokens;
    block comments ignore line tokens. Quoted text and escapes are retained for
    the closed declaration grammar to reject, not mistaken for comment starts.
    Each comment is blanked with whitespace rather than concatenating tokens.
    Any assignment example in comments is a WARNING-level rejection, including
    placeholders: comments must explain semantics, never declare fields.
    """
    code = list(text)
    errors = []
    index = 0
    length = len(text)
    while index < length:
        if text[index] in ('"', "'"):
            quote = text[index]
            index += 1
            while index < length:
                if text[index] == "\\":
                    index += 2
                elif text[index] == quote:
                    index += 1
                    break
                else:
                    index += 1
            continue
        if text.startswith("//", index):
            start = index
            end = text.find("\n", index + 2)
            end = length if end < 0 else end
        elif text.startswith("/*", index):
            start = index
            close = text.find("*/", index + 2)
            if close < 0:
                number = text.count("\n", 0, start) + 1
                errors.append(f"{path}:{number}: unterminated block comment")
                end = length
            else:
                end = close + 2
        else:
            index += 1
            continue
        for position in range(start, end):
            if text[position] == "=":
                number = text.count("\n", 0, position) + 1
                errors.append(f"{path}:{number}: WARNING: comment assignment forbidden in Proto draft")
            if text[position] != "\n":
                code[position] = " "
        index = end
    return "".join(code), errors


def _proto_draft_errors(path, text):
    """Closed review grammar: every field assignment is deferred, even if marked.

    Only message/service blocks, deferred fields and RPCs are allowed. Comments
    cannot supply missing declarations; unknown/malformed body lines fail closed.
    No real Proto package, import, enum assignment or concrete field can slip in.
    """
    errors = _binding_only_errors(path, text=text)
    if not re.search(r"^// 状态：pre-R4", text, re.M):
        errors.append(f"{path}: missing pre-R4 draft status")
    directives = re.findall(r"^// identity_authority:\s*(\S+)\s*$", text, re.M)
    if directives != ["verified-context-and-domain-relations"]:
        errors.append(f"{path}: identity authority must be verified context and domain relations")
    # Invert the gate: lex comments properly, then accept only the reviewed
    # placeholder declaration grammar. No numeric-literal blacklist is used.
    code, comment_errors = _proto_active_text(path, text)
    errors.extend(comment_errors)
    messages, rpcs, fields = {}, set(), set()
    block = None
    for number, raw in enumerate(code.splitlines(), 1):
        line = raw.strip()
        if not line:
            continue
        opening = re.fullmatch(r"(message|service)\s+(\w+)\s*\{", line)
        if opening and block is None:
            block = opening.groups()
            if block[0] == "message":
                if block[1] in messages:
                    errors.append(f"{path}:{number}: duplicate message {block[1]}")
                messages[block[1]] = {}
            continue
        if line == "}" and block is not None:
            block = None
            continue
        if block and block[0] == "message":
            field = re.fullmatch(r"(?:(?P<qualifier>optional|repeated)\s+)?(?P<type>[\w.]+|map\s*<[^>]+>)\s+(?P<name>\w+)\s*=\s*FIELD_NUMBER_AFTER_R4_FREEZE;", line)
            if not field:
                errors.append(f"{path}:{number}: deferred field number required: {line}")
            else:
                name = field.group("name")
                if name in messages[block[1]]:
                    errors.append(f"{path}:{number}: duplicate draft field: {name}")
                messages[block[1]][name] = (field.group("qualifier") or "", field.group("type"))
                fields.add(name)
                if TRANSPORT_KEY.fullmatch(name):
                    errors.append(f"{path}:{number}: binding-only transport field: {name}")
            continue
        if block and block[0] == "service":
            rpc = re.fullmatch(r"rpc (\w+)\((\w+)\) returns \((\w+)\);", line)
            if rpc:
                if rpc.group(1) in rpcs:
                    errors.append(f"{path}:{number}: duplicate RPC: {rpc.group(1)}")
                rpcs.add(rpc.group(1))
                if RPC_SIGNATURES.get(rpc.group(1)) != rpc.groups()[1:]:
                    errors.append(f"{path}:{number}: RPC signature differs from reviewed boundary: {rpc.group(1)}")
                continue
        errors.append(f"{path}:{number}: invalid review Proto declaration: {line}")
    if block:
        errors.append(f"{path}: unterminated draft block")
    if path.name == "principal-context.proto.txt":
        for message in PRINCIPAL_MESSAGES:
            if not messages.get(message):
                errors.append(f"{path}: required populated message {message}")
    else:
        for rpc in BOUNDARY_RPCS:
            if rpc not in rpcs:
                errors.append(f"{path}: required boundary RPC {rpc}")
        for field in ("command_hash", "object_version", "expires_at", "confirmation_token", "idempotency_key"):
            if field not in set(messages.get("ToolPreview", {})) | set(messages.get("ConfirmToolRequest", {})):
                errors.append(f"{path}: required tool confirmation field {field}")
    expected_messages = PRINCIPAL_FIELDS if path.name == "principal-context.proto.txt" else COMMERCE_FIELDS
    for message, expected_fields in expected_messages.items():
        for field in expected_fields:
            if field not in messages.get(message, {}):
                errors.append(f"{path}: required local draft field {message}.{field}")
        for field, signature in CRITICAL_FIELD_SIGNATURES.get(message, {}).items():
            if messages.get(message, {}).get(field) != signature:
                errors.append(f"{path}: field signature {message}.{field} requires {signature[0] or 'unqualified'} {signature[1]}")
    if not fields:
        errors.append(f"{path}: draft requires populated deferred fields")
    return errors


def _review_json(path, text):
    """Reject duplicate keys instead of letting json.loads silently overwrite."""
    def pairs(items):
        value = {}
        for key, child in items:
            if key in value:
                raise ValueError(f"duplicate key: {key}")
            value[key] = child
        return value
    try:
        node = json.loads(text, object_pairs_hook=pairs)
    except (ValueError, RecursionError) as exc:
        return None, [f"{path}: cannot read review JSON/JSON-compatible YAML: {exc}"]
    if not isinstance(node, dict):
        return None, [f"{path}: review contract must be an object"]
    return node, []


def _nonblank_rule(rule):
    if not isinstance(rule, dict) or rule.get("type") != "string" or type(rule.get("minLength")) is not int or rule["minLength"] < 1:
        return False
    try:
        pattern = re.compile(rule["pattern"])
        return not any(pattern.search(blank) for blank in ("", " ", "\t", "\n"))
    except (KeyError, TypeError, re.error):
        return False


def _envelope_schema_errors(path, text):
    schema, errors = _review_json(path, text)
    if schema is None:
        return errors
    errors.extend(_binding_only_errors(path, node=schema))

    def error(message):
        errors.append(f"{path}: {message}")

    allowed_keywords = {
        "$schema", "$comment", "title", "description", "type", "additionalProperties",
        "required", "properties", "minLength", "pattern", "enum", "format", "x-source", "x-classification",
    }

    def walk(node):
        if isinstance(node, dict):
            for key, value in node.items():
                if key not in allowed_keywords:
                    error(f"review envelope forbids bypass/prefill with {key}")
                if key == "properties" and isinstance(value, dict):
                    for rule in value.values():
                        walk(rule)  # Property names are not schema keywords.
                else:
                    walk(value)
        elif isinstance(node, list):
            for value in node:
                walk(value)
    walk(schema)
    props = schema.get("properties")
    required = schema.get("required")
    if not isinstance(props, dict):
        return errors + [f"{path}: stable envelope requires properties"]
    if (schema.get("$schema") != "https://json-schema.org/draft/2020-12/schema"
            or schema.get("type") != "object" or schema.get("additionalProperties") is not False
            or not isinstance(required, list) or required != list(ENVELOPE_FIELDS)
            or set(props) != set(ENVELOPE_FIELDS) | {"context"}):
        error("stable envelope requires closed layout and all stable fields")
    if any(field in props for field in ("user_id", "tenant_id", "session_id", "subject_id", "workspace_id", "buyer_subject_id")):
        error("identity fields belong in optional context")
    for field in ("event_id", "business_id", "idempotency_key", "aggregate_id", "aggregate_version", "type", "version", "producer"):
        if not _nonblank_rule(props.get(field)):
            error(f"nonblank business ID/version/producer required: {field}")
    idempotency = props.get("idempotency_key", {})
    if not isinstance(idempotency, dict) or idempotency.get("x-source") != "stable-business-intent":
        error("business idempotency must not use broker IDs/offsets")
    for field, values, diagnostic in (("domain_owner", DOMAIN_OWNERS, "domain owner"),
                                      ("kind", ("command", "fact", "behavior", "wakeup"), "command/fact/wakeup")):
        rule = props.get(field)
        if not isinstance(rule, dict) or rule.get("type") != "string" or rule.get("enum") != list(values):
            error(f"{diagnostic}: requires closed reviewed vocabulary")
    context = props.get("context")
    if isinstance(required, list) and "context" in required:
        error("optional context must not be required on every record")
    if not isinstance(context, dict):
        return errors + [f"{path}: optional context requires classified property contracts"]
    if (context.get("type") != "object" or context.get("additionalProperties") is not False
            or context.get("required", []) != []):
        error("optional context and every identity field must remain optional/closed")
    context_props = context.get("properties")
    if not isinstance(context_props, dict) or set(context_props) != set(CONTEXT_CLASSIFICATIONS):
        error("optional context requires exactly reviewed classified fields")
        context_props = context_props if isinstance(context_props, dict) else {}
    for field, classification in CONTEXT_CLASSIFICATIONS.items():
        rule = context_props.get(field)
        if not _nonblank_rule(rule) or rule.get("x-classification") != classification:
            error(f"context classification/nonblank field required: {field}")
    timestamp, payload = props.get("occurred_at"), props.get("payload")
    if not isinstance(timestamp, dict) or timestamp.get("type") != "string" or timestamp.get("format") != "date-time":
        error("stable envelope requires date-time occurred_at")
    if not isinstance(payload, dict) or payload.get("type") != "object":
        error("stable envelope requires domain payload object")
    return errors


def _binding_example_errors(path, text):
    binding, errors = _review_json(path, text)
    if binding is None:
        return errors
    broker = "kafka" if path.name == "bindings.kafka.yaml.example" else "rocketmq"
    allowed = ("fact", "behavior") if broker == "kafka" else ("command", "wakeup")
    if binding.get("broker") != broker or BINDING_MARKER not in str(binding.get("status", "")):
        errors.append(f"{path}: binding requires broker role {broker} and {BINDING_MARKER} status")
    if set(binding) != {"status", "format", "broker", "bindings", "review_notes"}:
        errors.append(f"{path}: closed binding example requires reviewed root keys")
    rows = binding.get("bindings")
    if not isinstance(rows, list) or not rows:
        return errors + [f"{path}: binding requires populated records"]
    found = set()
    for index, row in enumerate(rows):
        location = f"{path}:bindings[{index}]"
        if not isinstance(row, dict):
            errors.append(f"{location}: binding record must be object")
            continue
        contract = row.get("contract")
        expected = ASYNC_CATALOG.get(contract) if isinstance(contract, str) else None
        if expected is None:
            errors.append(f"{location}: unknown domain contract: {contract}")
            continue
        if contract in found:
            errors.append(f"{location}: duplicate binding contract: {contract}")
        found.add(contract)
        if row.get("domain_owner") != expected[0]:
            errors.append(f"{location}: domain owner must be {expected[0]}")
        if row.get("kind") not in allowed or row.get("kind") != expected[1]:
            errors.append(f"{location}: broker role {broker} forbids this contract kind")
        if row.get("business_ids") != list(expected[2]):
            errors.append(f"{location}: stable business IDs required; no broker IDs/offsets")
        required = {"domain_owner", "contract", "kind", "business_ids", "topic", "consumer_group", "retention", "partition_key", "tag"}
        if set(row) != required:
            errors.append(f"{location}: closed binding record requires reviewed keys")
        for key in ("topic", "consumer_group", "retention", "partition_key", "tag"):
            value = row.get(key)
            if not isinstance(value, str) or BINDING_MARKER not in value:
                errors.append(f"{location}.{key}: concrete binding requires local {BINDING_MARKER}")
    for contract, (_, kind, _) in ASYNC_CATALOG.items():
        if kind in allowed and contract not in found:
            errors.append(f"{path}: missing {broker} binding example {contract}")
    return errors


# Task 6: explicitly dispatched JSON-compatible YAML review semantics. No YAML
# dependency, no SQL evaluation, no table/provisioning definitions. Only analytics
# paths below receive this grammar; arbitrary Markdown/R4 checks stay intact.
ANALYTICS_FILES = {
    "contracts/event-catalog.yaml": "events",
    "semantics/metrics/v1.yaml": "metrics",
    "semantics/dimensions/v1.yaml": "dimensions",
    "semantics/attribution/v1.yaml": "policies",
    "quality/rules.yaml": "rules",
}
METRIC_FIELDS = (
    "name", "version", "numerator", "denominator", "dedup_key", "window",
    "attribution_window", "late_event_policy", "filters", "dimensions", "source_events", "owner",
)
FIRST_METRICS = {
    "ai_request_success_rate": "ai/billing", "provider_p99_ms": "ai/billing",
    "ai_tokens": "ai/billing", "ai_cost_rmb_minor": "ai/billing",
    "product_exposure_click_rate": "commerce/trade", "add_to_cart_rate": "commerce/trade",
    "payment_conversion_rate": "commerce/trade", "refund_quantity_rate": "commerce/trade",
    "review_rate": "commerce/review", "chat_initiated_purchase_rate": "commerce/messaging",
    "coupon_claim_rate": "commerce/marketing", "coupon_redemption_rate": "commerce/marketing",
    "seckill_success_rate": "commerce/inventory", "ai_recommendation_conversion_rate": "commerce/trade",
}
REQUIRED_DIMENSIONS = {
    "subject_id", "session_id", "actor_key", "workspace_id", "product_id", "merchant_id",
    "shop_id", "model_id", "provider_id", "recommendation_id", "coupon_template_id", "activity_id",
}
DATA_CLASSIFICATIONS = {
    "personal-pseudonymous", "ai-workspace-reference", "business-reference", "operational-correlation",
}
FORBIDDEN_ANALYTICS_FIELDS = {
    "email", "phone", "mobile", "address", "shipping_address", "ip_address", "raw_ip", "jwt",
    "authorization", "api_key", "access_token", "refresh_token", "confirmation_token", "cookie",
    "password", "prompt", "completion", "chat_text", "message_text", "review_text",
    "participant_list", "attachment_url",
}
QUALITY_ACTIONS = {
    "required-ids": "quarantine-and-alert", "time-skew": "quarantine-and-alert",
    "unknown-schema": "quarantine-and-alert", "duplicate-rate": "dedup-and-alert",
    "forbidden-pii": "sanitize-quarantine-and-alert", "late-rate": "recompute-and-alert",
    "source-event-gaps": "mark-incomplete-and-alert",
}
# These are reviewed producing transitions, not deployed/wire schema names. Use
# the state-machine tables to verify command/next-state and populated Outbox.
ANALYTICS_TRANSITIONS = {
    "CheckoutConfirmed": ("Order", "ConfirmCheckout", ("PENDING_PAYMENT",)),
    "PaymentSucceeded": ("Payment", "ConfirmSuccess", ("SUCCEEDED",)),
    "FulfillmentCompleted": ("Fulfillment", "ConfirmReceipt/FinalizeAIGroup", ("DELIVERED",)),
    "RefundSucceeded": ("AfterSale", "ConfirmRefund", ("SUCCEEDED",)),
    "CouponClaimed": ("Coupon", "ClaimCoupon", ("AVAILABLE",)),
    "CouponRedeemed": ("Coupon", "RedeemCoupon", ("REDEEMED",)),
    "CouponReleased": ("Coupon", "ReleaseCouponLock/ExpireReleasedCoupon", ("AVAILABLE", "EXPIRED")),
    "ReviewSubmitted": ("Review", "SubmitReview", ("PENDING_MODERATION",)),
    "ReviewModerated": ("Review", "PublishReview/RejectReview/HideReview/RestoreReview/RemoveReview", ("PUBLISHED", "HIDDEN", "REJECTED", "REMOVED")),
    "ConversationDraftCreated": ("Conversation", "CreateConversationDraft", ("DRAFT",)),
    "ConversationInitiated": ("Conversation", "OpenConversation", ("ACTIVE",)),
}
ANALYTICS_EVENT_ROLES = {
    "AIRequestCompleted": ("ai-fact", "ai/billing"),
    "ProviderAttemptCompleted": ("ai-fact", "ai/billing"),
    "AIUsageSettled": ("ai-fact", "ai/billing"),
    "ProductExposed": ("commerce-behavior", "commerce/trade"),
    "PageViewed": ("commerce-behavior", "commerce/trade"),
    "SearchPerformed": ("commerce-behavior", "commerce/trade"),
    "ProductClicked": ("commerce-behavior", "commerce/trade"),
    "CouponOfferExposed": ("commerce-behavior", "commerce/marketing"),
    "ConversationOpened": ("commerce-behavior", "commerce/messaging"),
    "ConversationMessageSent": ("commerce-behavior", "commerce/messaging"),
    "CartAdded": ("commerce-business-fact", "commerce/trade"),
    "CheckoutConfirmed": ("commerce-business-fact", "commerce/trade"),
    "PaymentSucceeded": ("commerce-business-fact", "commerce/trade"),
    "FulfillmentCompleted": ("commerce-business-fact", "commerce/trade"),
    "RefundSucceeded": ("commerce-business-fact", "commerce/trade"),
    "CouponClaimed": ("commerce-business-fact", "commerce/marketing"),
    "CouponRedeemed": ("commerce-business-fact", "commerce/marketing"),
    "CouponReleased": ("commerce-business-fact", "commerce/marketing"),
    "ReviewSubmitted": ("commerce-business-fact", "commerce/review"),
    "ReviewModerated": ("commerce-business-fact", "commerce/review"),
    "ConversationDraftCreated": ("commerce-business-fact", "commerce/messaging"),
    "ConversationInitiated": ("commerce-business-fact", "commerce/messaging"),
    "SeckillAttemptRecorded": ("commerce-business-fact", "commerce/inventory"),
    "SeckillReservationAccepted": ("commerce-business-fact", "commerce/inventory"),
    "AIRecommendationCreated": ("ai-commerce-cross-domain", "commerce/trade"),
    "AICreditGranted": ("ai-commerce-cross-domain", "ai/billing"),
    "AISubscriptionActivated": ("ai-commerce-cross-domain", "ai/billing"),
}
ANALYTICS_POLICIES = {
    "none": ("none", (), "no-cross-event-join", ("AIRequestCompleted", "ProviderAttemptCompleted", "AIUsageSettled")),
    "exposure_click": ("PT30M", ("exposure_id", "actor_key", "product_id", "shop_id"), "exact-reference-first-match", ("ProductExposed", "ProductClicked")),
    "click_cart": ("PT24H", ("click_id", "actor_key", "product_id", "shop_id"), "exact-reference-first-match", ("ProductClicked", "CartAdded")),
    "checkout_payment": ("P7D", ("checkout_id",), "valid-authoritative-payment", ("CheckoutConfirmed", "PaymentSucceeded")),
    "paid_line_refund": ("P30D", ("merchant_order_id", "line_no"), "exact-reference-first-match", ("CheckoutConfirmed", "PaymentSucceeded", "RefundSucceeded")),
    "delivered_line_review": ("P30D", ("merchant_order_id", "line_no"), "exact-reference-first-match", ("FulfillmentCompleted", "ReviewSubmitted")),
    "chat_purchase": ("P7D", ("buyer_subject_id", "shop_id"), "last-eligible-touch", ("ConversationInitiated", "CheckoutConfirmed", "PaymentSucceeded")),
    "coupon_offer_claim": ("PT24H", ("actor_key", "coupon_template_id", "shop_id"), "last-eligible-touch", ("CouponOfferExposed", "CouponClaimed")),
    "coupon_claim_redeem": ("P30D", ("coupon_instance_id", "subject_id"), "exact-reference-first-match", ("CouponClaimed", "CouponRedeemed")),
    "seckill_order": ("PT24H", ("seckill_attempt_id", "allocation_id", "reservation_id"), "exact-reference-first-match", ("SeckillAttemptRecorded", "SeckillReservationAccepted", "CheckoutConfirmed")),
    "ai_recommendation": ("P7D", ("recommendation_id", "actor_key", "product_id", "shop_id"), "last-eligible-touch", ("AIRecommendationCreated", "ProductExposed", "ProductClicked", "CartAdded", "CheckoutConfirmed", "PaymentSucceeded")),
}
METRIC_POLICY = {
    "ai_request_success_rate": "none", "provider_p99_ms": "none", "ai_tokens": "none",
    "ai_cost_rmb_minor": "none", "product_exposure_click_rate": "exposure_click",
    "add_to_cart_rate": "click_cart", "payment_conversion_rate": "checkout_payment",
    "refund_quantity_rate": "paid_line_refund", "review_rate": "delivered_line_review",
    "chat_initiated_purchase_rate": "chat_purchase", "coupon_claim_rate": "coupon_offer_claim",
    "coupon_redemption_rate": "coupon_claim_redeem", "seckill_success_rate": "seckill_order",
    "ai_recommendation_conversion_rate": "ai_recommendation",
}
STANDALONE_METRIC_SOURCES = {
    "ai_request_success_rate": ["AIRequestCompleted"], "provider_p99_ms": ["ProviderAttemptCompleted"],
    "ai_tokens": ["AIUsageSettled"], "ai_cost_rmb_minor": ["AIUsageSettled"],
}


# Narrow review semantics, not an expression/SQL engine. Each operand is an
# event-qualified declared field (or a producing-state predicate). Exact grain
# and predicate contracts keep a nonblank but contradictory definition out.
# Availability is always derived from the supplied catalog, not this registry.
def _measure(operation, operands, predicates, grain):
    return {"operation": operation, "operands": operands, "predicates": predicates, "grain": grain}


MEASURES = {
    "ai_request_success_rate": (
        _measure("count-distinct", ["AIRequestCompleted:payload.request_id"], {"AIRequestCompleted:payload.outcome": "success"}, ["request_id"]),
        _measure("count-distinct", ["AIRequestCompleted:payload.request_id"], {"AIRequestCompleted:kind": "fact"}, ["request_id"])),
    "provider_p99_ms": (
        _measure("nearest-rank-p99", ["ProviderAttemptCompleted:payload.latency_ms"], {"ProviderAttemptCompleted:payload.latency_ms": ">=0"}, ["request_id", "provider_attempt_id"]),
        _measure("sample-count-not-divisor", ["ProviderAttemptCompleted:payload.provider_attempt_id"], {"ProviderAttemptCompleted:kind": "fact"}, ["request_id", "provider_attempt_id"])),
    "ai_tokens": (
        _measure("sum", ["AIUsageSettled:payload.input_tokens", "AIUsageSettled:payload.output_tokens"], {"AIUsageSettled:emission.next_states": "SETTLED"}, ["usage_settlement_id"]),
        _measure("not-applicable", ["AIUsageSettled:payload.usage_settlement_id"], {"AIUsageSettled:kind": "fact"}, ["usage_settlement_id"])),
    "ai_cost_rmb_minor": (
        _measure("sum", ["AIUsageSettled:payload.cost_rmb_minor"], {"AIUsageSettled:payload.currency": "RMB", "AIUsageSettled:emission.next_states": "SETTLED"}, ["usage_settlement_id"]),
        _measure("not-applicable", ["AIUsageSettled:payload.usage_settlement_id"], {"AIUsageSettled:kind": "fact"}, ["usage_settlement_id"])),
    "product_exposure_click_rate": (
        _measure("count-converted-cohort", ["ProductExposed:payload.exposure_id", "ProductClicked:payload.exposure_id"], {"ProductClicked:payload.consent": "true", "ProductClicked:payload.bot": "false"}, ["exposure_id"]),
        _measure("count-distinct", ["ProductExposed:payload.exposure_id"], {"ProductExposed:payload.consent": "true", "ProductExposed:payload.bot": "false"}, ["exposure_id"])),
    "add_to_cart_rate": (
        _measure("count-converted-cohort", ["ProductClicked:payload.click_id", "CartAdded:payload.click_id"], {"CartAdded:payload.quantity_delta": ">0"}, ["click_id"]),
        _measure("count-distinct", ["ProductClicked:payload.click_id"], {"ProductClicked:payload.consent": "true", "ProductClicked:payload.bot": "false"}, ["click_id"])),
    "payment_conversion_rate": (
        _measure("count-converted-cohort", ["CheckoutConfirmed:payload.checkout_id", "PaymentSucceeded:payload.checkout_id"], {"PaymentSucceeded:payload.valid_checkout_payment": "true", "PaymentSucceeded:payload.currency": "RMB"}, ["checkout_id"]),
        _measure("count-distinct", ["CheckoutConfirmed:payload.checkout_id"], {"CheckoutConfirmed:emission.next_states": "PENDING_PAYMENT"}, ["checkout_id"])),
    "refund_quantity_rate": (
        _measure("sum-refunded-units-capped-at-paid-units", ["RefundSucceeded:payload.refunded_quantity"], {"RefundSucceeded:emission.next_states": "SUCCEEDED", "RefundSucceeded:payload.refund_kind": "paid-line-merchandise"}, ["refund_id", "merchant_order_id", "line_no"]),
        _measure("sum", ["CheckoutConfirmed:payload.lines[].quantity"], {"PaymentSucceeded:payload.valid_checkout_payment": "true"}, ["merchant_order_id", "line_no"])),
    "review_rate": (
        _measure("count-converted-cohort", ["ReviewSubmitted:payload.merchant_order_id", "ReviewSubmitted:payload.lineNo"], {"ReviewSubmitted:emission.next_states": "PENDING_MODERATION"}, ["merchant_order_id", "line_no"]),
        _measure("count-distinct", ["FulfillmentCompleted:payload.merchant_order_id", "FulfillmentCompleted:payload.delivered_lines[].line_no"], {"FulfillmentCompleted:payload.delivered_lines[].review_eligible": "true"}, ["merchant_order_id", "line_no"])),
    "chat_initiated_purchase_rate": (
        _measure("count-converted-cohort", ["ConversationInitiated:payload.conversation_id", "CheckoutConfirmed:payload.lines[].line_no"], {"PaymentSucceeded:payload.valid_checkout_payment": "true"}, ["conversation_id"]),
        _measure("count-distinct", ["ConversationInitiated:payload.conversation_id"], {"ConversationInitiated:emission.next_states": "ACTIVE"}, ["conversation_id"])),
    "coupon_claim_rate": (
        _measure("count-converted-cohort", ["CouponOfferExposed:payload.exposure_id", "CouponClaimed:payload.coupon_instance_id"], {"CouponClaimed:emission.next_states": "AVAILABLE"}, ["exposure_id"]),
        _measure("count-distinct", ["CouponOfferExposed:payload.exposure_id"], {"CouponOfferExposed:payload.consent": "true", "CouponOfferExposed:payload.bot": "false"}, ["exposure_id"])),
    "coupon_redemption_rate": (
        _measure("count-converted-cohort", ["CouponRedeemed:payload.coupon_instance_id"], {"CouponRedeemed:emission.next_states": "REDEEMED"}, ["coupon_instance_id"]),
        _measure("count-distinct", ["CouponClaimed:payload.coupon_instance_id"], {"CouponClaimed:emission.next_states": "AVAILABLE"}, ["coupon_instance_id"])),
    "seckill_success_rate": (
        _measure("count-converted-cohort", ["SeckillAttemptRecorded:payload.seckill_attempt_id", "SeckillReservationAccepted:payload.reservation_id", "CheckoutConfirmed:payload.reservation_id"], {"CheckoutConfirmed:emission.next_states": "PENDING_PAYMENT"}, ["seckill_attempt_id"]),
        _measure("count-distinct", ["SeckillAttemptRecorded:payload.seckill_attempt_id"], {"SeckillAttemptRecorded:kind": "fact"}, ["seckill_attempt_id"])),
    "ai_recommendation_conversion_rate": (
        _measure("count-converted-cohort", ["ProductExposed:payload.recommendation_id", "CheckoutConfirmed:payload.lines[].recommendation_id"], {"CartAdded:payload.quantity_delta": ">0", "PaymentSucceeded:payload.valid_checkout_payment": "true"}, ["recommendation_id", "actor_key", "product_id", "shop_id"]),
        _measure("count-distinct", ["ProductExposed:payload.recommendation_id", "ProductExposed:payload.actor_key", "ProductExposed:payload.product_id", "ProductExposed:payload.shop_id"], {"ProductExposed:payload.consent": "true", "ProductExposed:payload.bot": "false"}, ["recommendation_id", "actor_key", "product_id", "shop_id"])),
}
METRIC_DEDUP_GRAINS = {
    "ai_request_success_rate": ["request_id"], "provider_p99_ms": ["request_id", "provider_attempt_id"],
    "ai_tokens": ["usage_settlement_id"], "ai_cost_rmb_minor": ["usage_settlement_id"],
    "product_exposure_click_rate": ["exposure_id"], "add_to_cart_rate": ["click_id", "cart_mutation_id"],
    "payment_conversion_rate": ["checkout_id", "payment_attempt_id"],
    "refund_quantity_rate": ["refund_id", "merchant_order_id", "line_no"],
    "review_rate": ["merchant_order_id", "line_no", "review_id"],
    "chat_initiated_purchase_rate": ["conversation_id", "merchant_order_id", "line_no"],
    "coupon_claim_rate": ["exposure_id", "coupon_instance_id"],
    "coupon_redemption_rate": ["coupon_instance_id", "checkout_id"],
    "seckill_success_rate": ["seckill_attempt_id", "allocation_id", "reservation_id"],
    "ai_recommendation_conversion_rate": ["recommendation_id", "actor_key", "product_id", "shop_id", "merchant_order_id", "line_no"],
}
GAP_SEMANTICS = {
    "absent_downstream_action": "normal-nonconversion-after-maturation",
    "referenced_record_missing": "incomplete-and-alert",
    "producer_watermark_discrepancy": "incomplete-and-alert",
    "maturation": "cohort-end-plus-attribution-duration-plus-late-grace",
}
POLICY_UNITS = {
    "none": ["business_id"], "exposure_click": ["exposure_id"], "click_cart": ["click_id"],
    "checkout_payment": ["checkout_id"], "paid_line_refund": ["refund_id", "merchant_order_id", "line_no"],
    "delivered_line_review": ["merchant_order_id", "line_no"], "chat_purchase": ["conversation_id"],
    "coupon_offer_claim": ["exposure_id"], "coupon_claim_redeem": ["coupon_instance_id"],
    "seckill_order": ["seckill_attempt_id"], "ai_recommendation": ["recommendation_id", "actor_key", "product_id", "shop_id"],
}


COHORT_ANCHORS = {
    "ai_request_success_rate": "AIRequestCompleted:payload.started_at",
    "provider_p99_ms": "ProviderAttemptCompleted:occurred_at",
    "ai_tokens": "AIUsageSettled:occurred_at", "ai_cost_rmb_minor": "AIUsageSettled:occurred_at",
    "product_exposure_click_rate": "ProductExposed:occurred_at",
    "add_to_cart_rate": "ProductClicked:occurred_at",
    "payment_conversion_rate": "CheckoutConfirmed:occurred_at",
    "refund_quantity_rate": "PaymentSucceeded:occurred_at",
    "review_rate": "FulfillmentCompleted:occurred_at",
    "chat_initiated_purchase_rate": "ConversationInitiated:occurred_at",
    "coupon_claim_rate": "CouponOfferExposed:occurred_at",
    "coupon_redemption_rate": "CouponClaimed:occurred_at",
    "seckill_success_rate": "SeckillAttemptRecorded:occurred_at",
    "ai_recommendation_conversion_rate": "ProductExposed:occurred_at",
}


def _credit_contract(name):
    if name == "none":
        # source_events is an allowed-source inventory, NOT an ordered chain.
        # A standalone metric requires only its own canonical business fact.
        return {
            "unit": ["metric-source-business-grain"], "cap": "not-applicable",
            "required_chain": [], "stage_order": "not-applicable",
            "paid_line_cap": "not-applicable", "temporal_rule": {"bound": "none"},
            "absent_action": "not-applicable",
        }
    chain = list(ANALYTICS_POLICIES[name][3])
    anchor = chain[0] + ":occurred_at"
    if name == "paid_line_refund":
        anchor = "PaymentSucceeded:occurred_at"
    elif name == "ai_recommendation":
        anchor = "ProductExposed:occurred_at"
    eligibility = {"checkout_payment": "trust-valid-checkout-association-no-confirmation-deadline",
                   "coupon_claim_redeem": "trust-committed-core-redemption-no-processing-expiry"}.get(name, "committed-source-predicates")
    return {
        "unit": POLICY_UNITS[name],
        "cap": "sum-refunded-units-capped-at-paid-units" if name == "paid_line_refund" else ("not-applicable" if name == "none" else "one-per-cohort-unit"),
        "required_chain": chain,
        "stage_order": "nondecreasing-event-time",
        "paid_line_cap": "one-winning-lineage" if name in ("chat_purchase", "ai_recommendation") else "not-applicable",
        "temporal_rule": {"anchor": anchor, "outcome_time": chain[-1] + ":occurred_at", "bound": "none" if name == "none" else "attribution-duration-only", "business_eligibility": eligibility},
        "absent_action": "normal-nonconversion-after-maturation",
    }


def _analytics_location(path):
    for root in path.parents:
        if root.name == "analytics":
            relative = path.relative_to(root).as_posix()
            if relative in ANALYTICS_FILES:
                return root, relative
    return None


def _analytics_bundle_errors(root, supplied):
    """Resolve sibling definitions in the same bundle, never repository fallback.

    Explicitly supplied paths/text take precedence. Missing/malformed sibling
    files fail closed. The gate validates definitions, not runtime messages or
    executing expression strings; prose correctness still needs self-review.
    """
    errors, nodes, paths = [], {}, {}
    for relative in ANALYTICS_FILES:
        path = root / relative
        paths[relative] = path
        try:
            text = supplied[path] if path in supplied else path.read_text(encoding="utf-8")
        except (OSError, UnicodeError) as exc:
            errors.append(f"{path}: cannot read analytics definition: {exc}")
            continue
        node, parse_errors = _review_json(path, text)
        errors.extend(parse_errors)
        if node is not None:
            nodes[relative] = node
            errors.extend(_binding_only_errors(path, node=node))
            if re.search(r"\b(?:CREATE|ALTER|DROP)\s+TABLE\b|\bENGINE\s*=", text, re.I):
                errors.append(f"{path}: semantics-only: SQL DDL/ClickHouse table definitions forbidden")

    def error(relative, location, message):
        errors.append(f"{paths[relative]}:{location}: {message}")

    def blank(value):
        return not isinstance(value, str) or not value.strip()

    def strings(value):
        return isinstance(value, list) and bool(value) and all(not blank(v) for v in value) and len(set(value)) == len(value)

    def closed(relative, location, value, fields):
        if not isinstance(value, dict):
            error(relative, location, "record must be object")
            return False
        for field in fields:
            if field not in value or value[field] is None or value[field] == "" or value[field] == [] or value[field] == {}:
                error(relative, location, f"requires nonempty {field}")
        if set(value) - set(fields):
            error(relative, location, "unknown fields: " + ", ".join(sorted(set(value) - set(fields))))
        return True

    def text_field(relative, location, value, field):
        if blank(value.get(field)):
            error(relative, location, f"{field} must be nonblank text")

    def list_field(relative, location, value, field):
        if not strings(value.get(field)):
            error(relative, location, f"{field} requires unique nonblank strings")
            return []
        return value[field]

    def enum(relative, location, value, field, allowed):
        candidate = value.get(field)
        if not isinstance(candidate, str) or candidate not in allowed:
            error(relative, location, f"invalid {field}: {candidate!r}; expected {sorted(allowed)}")

    def duration(relative, location, value, field):
        candidate = value.get(field)
        if not isinstance(candidate, str) or not re.fullmatch(r"P(?:[1-9]\d*D|T[1-9]\d*[HMS])", candidate):
            error(relative, location, f"{field} requires positive day/hour/minute/second duration")

    records = {}
    for relative, collection in ANALYTICS_FILES.items():
        node = nodes.get(relative)
        if node is None:
            records[relative] = []
            continue
        extra = {"contracts/event-catalog.yaml": ("envelope_required", "envelope_optional_context"),
                 "quality/rules.yaml": ("forbidden_fields", "gap_semantics")}.get(relative, ())
        closed(relative, "$", node, ("status", "format", "version", "notes", collection, *extra))
        text_field(relative, "$", node, "status")
        if "pre-R4" not in str(node.get("status", "")):
            error(relative, "$", "requires pre-R4 status")
        text_field(relative, "$", node, "format")
        enum(relative, "$", node, "version", {"v1"})
        list_field(relative, "$", node, "notes")
        rows = node.get(collection)
        if not isinstance(rows, list) or not rows:
            error(relative, "$", f"{collection} requires populated records")
            records[relative] = []
            continue
        valid, seen = [], set()
        for index, row in enumerate(rows):
            location = f"{collection}[{index}]"
            if not isinstance(row, dict):
                error(relative, location, "record must be object")
                continue
            valid.append((location, row))
            name = row.get("name")
            if blank(name):
                error(relative, location, "name must be nonblank text")
            elif name in seen:
                error(relative, location, f"duplicate name {name}")
            else:
                seen.add(name)
        records[relative] = valid

    event_rows = records["contracts/event-catalog.yaml"]
    event_names = {row["name"] for _, row in event_rows if isinstance(row.get("name"), str)}
    dimensions = {row["name"] for _, row in records["semantics/dimensions/v1.yaml"] if isinstance(row.get("name"), str)}
    policies = {row["name"] for _, row in records["semantics/attribution/v1.yaml"] if isinstance(row.get("name"), str)}

    def sources(relative, location, row):
        values = list_field(relative, location, row, "source_events")
        for name in values:
            if name not in event_names:
                error(relative, location, f"unknown source_event {name}")
        return values

    def coverage(relative, required):
        found = {row["name"] for _, row in records[relative] if isinstance(row.get("name"), str)}
        for name in sorted(set(required) - found):
            error(relative, "$", f"missing required name {name}")

    # Envelope/category/producer and stable keys are locally checked, not just
    # existence. Shared envelope is read to catch drift without editing it.
    relative = "contracts/event-catalog.yaml"
    node = nodes.get(relative, {})
    envelope_path = REPOSITORY_ROOT / "docs/contracts/async-envelope.schema.json"
    try:
        envelope_text = supplied.get(envelope_path, envelope_path.read_text(encoding="utf-8"))
        envelope, envelope_errors = _review_json(envelope_path, envelope_text)
        errors.extend(envelope_errors)
    except (OSError, UnicodeError) as exc:
        envelope = None
        error(relative, "$", f"cannot read shared envelope: {exc}")
    if node.get("envelope_required") != list(ENVELOPE_FIELDS) or (envelope and node.get("envelope_required") != envelope.get("required")):
        error(relative, "$", "envelope_required must match shared envelope")
    if node.get("envelope_optional_context") != ["context." + key for key in CONTEXT_CLASSIFICATIONS]:
        error(relative, "$", "optional context must match shared optional context; no mandatory identity")
    coverage(relative, ANALYTICS_EVENT_ROLES)
    stable_keys = set(ENVELOPE_FIELDS) | {"line_no", "actor_key", "orderNo:lineNo"}
    for location, row in event_rows:
        closed(relative, location, row, ("name", "version", "category", "kind", "domain_owner", "producer", "data_classification", "dedup_key", "minimal_fields", "optional_fields", "emission"))
        enum(relative, location, row, "version", {"v1"})
        enum(relative, location, row, "category", {v[0] for v in ANALYTICS_EVENT_ROLES.values()})
        enum(relative, location, row, "domain_owner", set(DOMAIN_OWNERS))
        enum(relative, location, row, "data_classification", DATA_CLASSIFICATIONS)
        text_field(relative, location, row, "producer")
        expected_kind = "behavior" if row.get("category") == "commerce-behavior" else "fact"
        enum(relative, location, row, "kind", {expected_kind})
        name = row.get("name")
        role = ANALYTICS_EVENT_ROLES.get(name) if isinstance(name, str) else None
        if isinstance(name, str) and name and role is None:
            error(relative, location, f"event name missing from reviewed roles: {name}")
        if role and (row.get("category"), row.get("domain_owner")) != role:
            error(relative, location, "category/domain_owner differs from reviewed domain owner")
        producer = row.get("producer")
        if isinstance(producer, str) and ("browser" in producer.lower() or "direct-kafka" in producer.lower()
                                          or (expected_kind == "behavior" and "behavior-collector" not in producer)
                                          or (expected_kind == "fact" and "behavior-collector" in producer)):
            error(relative, location, "producer must be authenticated service fact recorder or mediated Behavior Collector")
        fields = list_field(relative, location, row, "minimal_fields")
        optional = list_field(relative, location, row, "optional_fields")
        for field in fields + optional:
            leaf = field.rsplit(".", 1)[-1]
            if TRANSPORT_KEY.fullmatch(leaf):
                error(relative, location, f"binding-only transport field {field}")
            if leaf.lower() in FORBIDDEN_ANALYTICS_FIELDS:
                error(relative, location, f"forbidden PII field {field}")
            if not re.fullmatch(r"(?:payload|context)\.[A-Za-z_][A-Za-z0-9_:]*(?:\[\]\.[A-Za-z_][A-Za-z0-9_]*)?", field):
                error(relative, location, f"minimal_fields must reference domain payload/optional context: {field}")
            if field.startswith("context.") and field[8:] not in CONTEXT_CLASSIFICATIONS:
                error(relative, location, "minimal_fields has unclassified context")
            if leaf.endswith("_id") or leaf in ("lineNo", "orderNo:lineNo", "actor_key"):
                stable_keys.add("line_no" if leaf == "lineNo" else leaf)
        keys = list_field(relative, location, row, "dedup_key")
        for key in keys:
            if key not in fields and key not in ENVELOPE_FIELDS:
                error(relative, location, f"dedup_key not a declared stable field: {key}")
            if not (key in ("business_id", "idempotency_key", "aggregate_id") or re.fullmatch(r"payload\.(?:\w+_id|orderNo:lineNo|lineNo)", key)):
                error(relative, location, f"dedup_key must use business anchors, never broker ID/offset: {key}")
        # Task 5 shared fact IDs still have to be present, at their original grain.
        shared = ASYNC_CATALOG.get(name) if isinstance(name, str) else None
        if shared:
            for identifier in shared[2]:
                if "payload." + identifier not in fields:
                    error(relative, location, f"minimal_fields missing stable business ID {identifier}")
        emission = row.get("emission")
        if closed(relative, location + ".emission", emission, ("authority", "command", "next_states", "evidence")):
            for field in ("authority", "command", "evidence"):
                text_field(relative, location + ".emission", emission, field)
            list_field(relative, location + ".emission", emission, "next_states")
            if name == "AIRecommendationCreated" and not all(token in str(emission.get("evidence", "")) for token in ("recommendation_id", "exposure/click/cart", "immutable paid line")):
                error(relative, location, "recommendation propagation evidence must preserve server lineage across all stages")
            expected = ANALYTICS_TRANSITIONS.get(name) if isinstance(name, str) else None
            if expected and (emission.get("authority"), emission.get("command"), emission.get("next_states")) != (expected[0], expected[1], list(expected[2])):
                error(relative, location, "event-producing transition differs from authoritative state machine")
    # Cross-check declared commands against source table, not invented state text.
    state_path = REPOSITORY_ROOT / "docs/specs/state-machines.md"
    try:
        state_text = supplied.get(state_path, state_path.read_text(encoding="utf-8"))
        for name, (machine, commands, states) in ANALYTICS_TRANSITIONS.items():
            match = re.search(r"^## " + machine + r"\n([\s\S]*?)(?=^## |\Z)", state_text, re.M)
            rows = [_cells(line) for line in (match.group(1).splitlines() if match else [])]
            expected_states = set(states)
            covered_states = set()
            for command in commands.split("/"):
                command_states = set()
                for cells in rows:
                    if (cells and len(cells) == len(TRANSITION_COLUMNS) and cells[1] == command
                            and cells[4] != "无" and "Kafka" in cells[4]):
                        command_states |= set(re.findall(r"[A-Z_]+", cells[5]))
                if not command_states:
                    error(relative, "$", f"event-producing transition not found in {machine}: {name}/{command}")
                elif not command_states <= expected_states:
                    error(relative, "$", f"event-producing transition states differ in {machine}: {name}/{command}")
                covered_states |= command_states
            if covered_states != expected_states:
                error(relative, "$", f"event-producing transition states differ in {machine}: {name}")
    except (OSError, UnicodeError) as exc:
        error(relative, "$", f"cannot read authoritative state machines: {exc}")

    relative = "semantics/dimensions/v1.yaml"
    coverage(relative, REQUIRED_DIMENSIONS)
    for location, row in records[relative]:
        closed(relative, location, row, ("name", "version", "source", "authority", "data_classification", "missing_policy", "meaning"))
        enum(relative, location, row, "version", {"v1"})
        for source in list_field(relative, location, row, "source"):
            if source.rsplit(".", 1)[-1].lower() in FORBIDDEN_ANALYTICS_FIELDS:
                error(relative, location, f"forbidden PII dimension source {source}")
            if not re.fullmatch(r"(?:context|payload)\.[A-Za-z_][A-Za-z0-9_]*(?:\[\]\.[A-Za-z_][A-Za-z0-9_]*)?", source):
                error(relative, location, f"source must be event payload/optional context reference: {source}")
        text_field(relative, location, row, "meaning")
        enum(relative, location, row, "data_classification", DATA_CLASSIFICATIONS)
        enum(relative, location, row, "authority", {"verified-context-and-domain-relations", "consent-scoped-collector", "domain-event-snapshot"})
        enum(relative, location, row, "missing_policy", {"unknown-or-not-applicable", "exclude-required-join-and-alert"})
        name = row.get("name")
        if isinstance(name, str) and name in CONTEXT_CLASSIFICATIONS and (row.get("authority") != "verified-context-and-domain-relations"
                                                or row.get("data_classification") != CONTEXT_CLASSIFICATIONS[name]
                                                or row.get("missing_policy") != "unknown-or-not-applicable"):
            error(relative, location, "identity authority/classification/missing_policy must preserve optional verified context")

    # All source support comes from the supplied catalog declarations. No
    # event_key_extras and no inferred Shop/tenant or nested-line availability.
    declared_by_event, keys_by_event = {}, {}
    for _, row in event_rows:
        name = row.get("name")
        if not isinstance(name, str):
            continue
        fields = []
        for key in ("minimal_fields", "optional_fields"):
            if isinstance(row.get(key), list):
                fields.extend(f for f in row[key] if isinstance(f, str))
        declared_by_event[name] = set(fields) | set(ENVELOPE_FIELDS) | {"emission.next_states"}
        keys_by_event[name] = {"line_no" if f.rsplit(".", 1)[-1] == "lineNo" else f.rsplit(".", 1)[-1] for f in fields}
        keys_by_event[name].update(ENVELOPE_FIELDS)
        # This is the explicitly documented buyer_subject_id alias, not a
        # fabricated optional lineage field. Subject dimension source lists it.
        if "buyer_subject_id" in keys_by_event[name]:
            keys_by_event[name].add("subject_id")

    def check_operand(relative, location, operand, source_names):
        if not isinstance(operand, str) or ":" not in operand:
            error(relative, location, f"source-bound operand invalid: {operand!r}")
            return
        event, field = operand.split(":", 1)
        if event not in source_names or field not in declared_by_event.get(event, set()):
            error(relative, location, f"source-bound operand undeclared: {operand}")

    relative = "semantics/attribution/v1.yaml"
    coverage(relative, ANALYTICS_POLICIES)
    for location, row in records[relative]:
        row_fields = ("name", "version", "duration", "selection", "ordering", "missing_policy", "source_events", "credit_grain")
        # Empty join_keys is mandatory only for none; all ordinary policies
        # retain the populated-list contract. Root/record keys stay closed.
        if row.get("name") != "none":
            closed(relative, location, row, (*row_fields, "join_keys"))
        else:
            closed(relative, location, {k: v for k, v in row.items() if k != "join_keys"}, row_fields)
            if row.get("join_keys") != []:
                error(relative, location, "none join_keys must be an explicit empty list")
        enum(relative, location, row, "version", {"v1"})
        enum(relative, location, row, "ordering", {"single-source-canonicalization" if row.get("name") == "none" else "event-time-then-stable-id"})
        enum(relative, location, row, "missing_policy", {"referenced-missing-alert-absent-action-matures"})
        enum(relative, location, row, "selection", {"no-cross-event-join", "exact-reference-first-match", "valid-authoritative-payment", "last-eligible-touch"})
        if row.get("name") != "none":
            duration(relative, location, row, "duration")
        keys = list_field(relative, location, row, "join_keys") if row.get("name") != "none" else row.get("join_keys")
        if row.get("name") == "none" and keys != []:
            error(relative, location, "join_keys must be empty for single-source none policy")
        if not isinstance(keys, list) or not all(isinstance(key, str) for key in keys):
            keys = []
        values = sources(relative, location, row)
        for key in keys:
            if key not in stable_keys:
                error(relative, location, f"join_keys unknown stable key {key}")
        name = row.get("name")
        expected = ANALYTICS_POLICIES.get(name) if isinstance(name, str) else None
        if expected:
            for field, actual, wanted in (("duration", row.get("duration"), expected[0]),
                                          ("join_keys", keys, list(expected[1])),
                                          ("selection", row.get("selection"), expected[2]),
                                          ("source_events", values, list(expected[3]))):
                if actual != wanted:
                    error(relative, location, f"{field} must preserve reviewed {name} policy: {wanted}")
            credit = row.get("credit_grain")
            contract = _credit_contract(name)
            if not isinstance(credit, dict) or {k: v for k, v in credit.items() if k != "description"} != contract:
                error(relative, location, "credit_grain semantic definition/temporal_rule differs from reviewed bounded grain")
            if isinstance(credit, dict):
                text_field(relative, location + ".credit_grain", credit, "description")
                temporal = credit.get("temporal_rule")
                if isinstance(temporal, dict) and name != "none":
                    for field in ("anchor", "outcome_time"):
                        check_operand(relative, location + ".temporal_rule", temporal.get(field), values)
        # Recommendation lineage must be declared per stage, not inferred from
        # generic evidence or a globally available recommendation_id.
        if name == "ai_recommendation":
            for event, prefix in (("AIRecommendationCreated", "payload."), ("ProductExposed", "payload."), ("ProductClicked", "payload."), ("CartAdded", "payload."), ("CheckoutConfirmed", "payload.lines[].")):
                for key in ("recommendation_id", "actor_key", "product_id", "shop_id"):
                    # Checkout shop is explicitly the enclosing merchant-order
                    # snapshot, all other lineage fields are per immutable line.
                    field = "payload.shop_id" if event == "CheckoutConfirmed" and key == "shop_id" else prefix + key
                    check_operand(relative, location, event + ":" + field, values)

    relative = "semantics/metrics/v1.yaml"
    coverage(relative, FIRST_METRICS)
    for location, row in records[relative]:
        closed(relative, location, row, METRIC_FIELDS)
        enum(relative, location, row, "version", {"v1"})
        enum(relative, location, row, "owner", set(DOMAIN_OWNERS))
        text_field(relative, location, row, "attribution_window")
        metric_name = row.get("name")
        expected_measures = MEASURES.get(metric_name) if isinstance(metric_name, str) else None
        for index, side in enumerate(("numerator", "denominator")):
            measure = row.get(side)
            if (not isinstance(measure, dict) or expected_measures is None
                    or {k: v for k, v in measure.items() if k != "description"} != expected_measures[index]):
                error(relative, location, side + " semantic definition differs from reviewed operands/predicates/grain")
            if isinstance(measure, dict):
                text_field(relative, location + "." + side, measure, "description")
                operands = measure.get("operands")
                predicates = measure.get("predicates")
                source_names = row.get("source_events") if isinstance(row.get("source_events"), list) else []
                if isinstance(operands, list):
                    for operand in operands:
                        check_operand(relative, location + "." + side, operand, source_names)
                if isinstance(predicates, dict):
                    for operand, predicate in predicates.items():
                        check_operand(relative, location + "." + side, operand, source_names)
                        if operand.endswith(":emission.next_states"):
                            source = operand.split(":", 1)[0]
                            producer = next((e for _, e in event_rows if e.get("name") == source), {})
                            emission = producer.get("emission")
                            states = emission.get("next_states") if isinstance(emission, dict) else None
                            if not isinstance(states, list) or predicate not in states:
                                error(relative, location, f"source-bound predicate not emitted: {operand}={predicate}")
                if expected_measures and row.get("dedup_key") != METRIC_DEDUP_GRAINS[metric_name]:
                    error(relative, location, "metric grain dedup_key differs from reviewed business grain")
        list_field(relative, location, row, "filters")
        values = sources(relative, location, row)
        available = set().union(*(keys_by_event.get(name, set()) for name in values))
        for name in list_field(relative, location, row, "dimensions"):
            if name not in dimensions:
                error(relative, location, f"unknown dimension {name}")
            elif name not in available:
                error(relative, location, f"dimensions source has no {name}")
        for key in list_field(relative, location, row, "dedup_key"):
            if key not in available:
                error(relative, location, f"dedup_key source has no {key}")
            if key not in stable_keys or key in ("event_id", "version", "producer", "type", "kind", "occurred_at", "payload", "domain_owner", "aggregate_version"):
                error(relative, location, f"dedup_key must use stable business keys: {key}")
        policy = row.get("attribution_window")
        if not isinstance(policy, str) or policy not in policies:
            error(relative, location, f"unknown attribution_window {policy}")
        name = row.get("name")
        if isinstance(name, str) and name in FIRST_METRICS:
            if row.get("owner") != FIRST_METRICS[name]:
                error(relative, location, f"owner must be {FIRST_METRICS[name]}")
            if policy != METRIC_POLICY[name]:
                error(relative, location, f"attribution_window must be {METRIC_POLICY[name]}")
            expected_sources = STANDALONE_METRIC_SOURCES.get(name, list(ANALYTICS_POLICIES[METRIC_POLICY[name]][3]))
            if values != expected_sources:
                error(relative, location, f"source_events must preserve {name} metric inputs")
        window = row.get("window")
        if closed(relative, location + ".window", window, ("clock", "duration", "timezone", "anchor")):
            enum(relative, location + ".window", window, "clock", {"event-time"})
            enum(relative, location + ".window", window, "timezone", {"UTC"})
            enum(relative, location + ".window", window, "duration", {"P1D"})
            text_field(relative, location + ".window", window, "anchor")
            expected_anchor = COHORT_ANCHORS.get(metric_name) if isinstance(metric_name, str) else None
            if window.get("anchor") != expected_anchor:
                error(relative, location + ".window", "window cohort anchor must preserve the reviewed source-bound value")
            check_operand(relative, location + ".window", window.get("anchor"), values)
        late = row.get("late_event_policy")
        if closed(relative, location + ".late_event_policy", late, ("action", "grace", "recompute_horizon", "beyond_horizon")):
            for field, expected in (("action", "revise-cohort"), ("grace", "PT48H"), ("recompute_horizon", "P90D"), ("beyond_horizon", "quarantine-and-alert")):
                enum(relative, location + ".late_event_policy", late, field, {expected})

    relative = "quality/rules.yaml"
    node = nodes.get(relative, {})
    if node.get("gap_semantics") != GAP_SEMANTICS:
        error(relative, "$", "gap_semantics must distinguish absent action, missing reference, watermark discrepancy and maturation")
    forbidden = list_field(relative, "$", node, "forbidden_fields")
    if not FORBIDDEN_ANALYTICS_FIELDS <= set(forbidden):
        error(relative, "$", "forbidden_fields must cover credential/contact/private content denylist")
    categories = set()
    for location, row in records[relative]:
        closed(relative, location, row, ("name", "category", "check", "threshold", "window", "action", "owner", "source_events"))
        enum(relative, location, row, "category", set(QUALITY_ACTIONS))
        enum(relative, location, row, "owner", set(DOMAIN_OWNERS))
        text_field(relative, location, row, "check")
        duration(relative, location, row, "window")
        if set(sources(relative, location, row)) != event_names:
            error(relative, location, "source_events coverage must include every catalog event")
        category = row.get("category")
        if isinstance(category, str):
            categories.add(category)
        expected_action = QUALITY_ACTIONS.get(category) if isinstance(category, str) else None
        enum(relative, location, row, "action", {expected_action} if expected_action else set(QUALITY_ACTIONS.values()))
        value = row.get("threshold")
        if type(value) not in (int, float) or not math.isfinite(value) or value < 0:
            error(relative, location, "threshold must be finite nonnegative number")
        elif category in ("required-ids", "unknown-schema", "forbidden-pii") and value != 0:
            error(relative, location, "threshold must be zero for invalid IDs/schema/PII")
        elif category in ("duplicate-rate", "late-rate") and not 0 < value <= 1:
            error(relative, location, "threshold rate must be in (0,1]")
        elif category in ("time-skew", "source-event-gaps") and value <= 0:
            error(relative, location, "threshold seconds must be positive")
    for category in sorted(set(QUALITY_ACTIONS) - categories):
        error(relative, "$", f"missing quality category {category}")
    return errors


# Task 7 canonical policies: typed values, not document-wide keyword presence.
ENGINEERING_POLICIES = {
    "java-build-standard.md": {
        "go_module": "root go.mod retained", "go_work": "forbidden", "java": 21,
        "gradle_roots": 1, "version_catalog": "gradle/libs.versions.toml",
        "deployable_module": "one per deployable", "domain_boundary": "packages + ArchUnit",
        "framework_versions": dict.fromkeys(("Spring Boot", "MyBatis", "Flyway", "RocketMQ"), "post-R4 materialization"),
        "generator_versions": "exact pinned; latest forbidden",
    },
    "frontend-workspace-standard.md": {
        "manager": "pnpm workspace", "apps": ["customer-web", "operations-web"],
        "route_ownership": {"shopping": "customer-web", "merchant-management": "operations-web", "platform-management": "operations-web", "ai-operations": "operations-web", "analytics": "operations-web"},
        "shared_packages": ["ui", "api-client", "auth", "telemetry", "test-utils"],
        "shared_root": "packages/web", "duplicate_implementation": "forbidden",
        "generator_versions": "exact pinned; latest forbidden", "embed_removal": "after extraction acceptance",
    },
    "kustomize-standard.md": {
        "first_party_authority": "Kustomize only", "helm": "third-party charts only",
        "root": "deploy/kustomize", "layout": ["base", "components", "overlays"],
        "minimum": ["Deployment", "Service", "startupProbe", "readinessProbe", "livenessProbe", "Migration Job"],
        "deployability": "Phase 1", "ha": "Phase 8", "generator_versions": "exact pinned; latest forbidden",
    },
    "test-pyramid.md": {
        "unit": "colocated", "component": "colocated", "Testcontainers": "colocated",
        "top_level_tests": "cross-service system suites only", "eval": "separate; retained",
        "system_suites": ["system", "e2e", "load", "chaos", "compatibility"],
        "skip": "unverified; not PASS", "java_test_stack": ["JUnit 5", "Testcontainers", "ArchUnit"],
    },
    "post-r4-plan-template.md": {
        "first_read": "Freeze Manifest", "base_sha": "manifest.git_sha",
        "manifest_checksum": "raw-byte SHA-256", "r4_owned_digest": "full census digest recomputed from the frozen tree",
        "bindings": ["real files", "signatures", "field numbers", "versions", "test class/method", "Run", "fixtures", "prerequisites", "cleanup"],
        "reject": ["non-ancestor r4_base_sha", "R4-owned hash drift", "placeholders", "RED/GREEN without Run", "Review Focus without owner"],
        "authorization": "no implementation before materialization PASS",
    },
}
ENGINEERING_LOCAL_REQUIREMENTS = {
    "java-build-standard.md": {"Module and package boundaries": ("ArchUnit", "JUnit 5", "Testcontainers"), "Flyway baseline": ("Baseline", "checksum", "失败关闭"), "Generated code": ("Buf", "禁止手改", "latest")},
    "frontend-workspace-standard.md": {"Extraction and embed gate": ("go:embed", "旧 URL", "鉴权", "Vite", "禁止复制")},
    "kustomize-standard.md": {"Minimum deployability": ("Deployment", "Service", "Probe", "Migration Job", "失败关闭")},
    "test-pyramid.md": {"Ownership and evidence": ("契约", "集成", "E2E", "负载", "Chaos", "Eval", "SKIP")},
    "post-r4-plan-template.md": {"Materialization gate": ("git merge-base --is-ancestor", "r4_base_sha", "R4-owned", "...", "corresponding tests", "RED", "GREEN", "Run", "owner")},
}


def _engineering_document_errors(path, text):
    if path.name not in ENGINEERING_POLICIES:
        return []
    errors = []
    visible = re.sub(r"<!--[\s\S]*?-->", "", text)
    lines = list(_lines(visible))
    blocks = []
    for number, line, language in lines:
        if language == "engineering":
            if not blocks or number != blocks[-1][-1][0] + 1:
                blocks.append([])
            blocks[-1].append((number, line))
    if len(blocks) != 1:
        errors.append(f"{path}: engineering policy requires exactly one active block")
    else:
        node, parse_errors = _review_json(path, "\n".join(line for _, line in blocks[0]))
        errors.extend(parse_errors)
        if node is not None:
            expected = ENGINEERING_POLICIES[path.name]
            for field in node.keys() | expected.keys():
                if field not in expected or field not in node or type(node[field]) is not type(expected[field]) or node[field] != expected[field]:
                    errors.append(f"{path}: engineering policy field {field}: expected {expected.get(field)!r}")
    sections = {}
    current = None
    for _, line, language in lines:
        if language is not None:
            continue
        heading = HEADING.match(line)
        if heading:
            current = _clean(heading.group(2))
            sections.setdefault(current, [])
        elif current is not None:
            sections[current].append(line)
    for title, tokens in ENGINEERING_LOCAL_REQUIREMENTS[path.name].items():
        body = "\n".join(sections.get(title, []))
        for token in tokens:
            if token not in body:
                errors.append(f"{path}: {title}: missing local requirement {token}")
    return errors


_PLAN_PLACEHOLDER = re.compile(r"corresponding\s+tests|待冻结绑定|FIELD_NUMBER_AFTER_R4_FREEZE|\b(?:TODO|TBD|placeholder)\b", re.I)


def _has_plan_placeholder(value, context):
    """Keep grammar exceptions local: generics in signatures, Go patterns in commands.

    No global exemption for angle brackets or ellipsis. Unknown angle tokens,
    standalone ellipsis and missing bindings still fail throughout the ledger.
    """
    if _PLAN_PLACEHOLDER.search(value):
        return True
    if context in ("class", "method", "parent_function", "subtest_selector", "test", "exact_test_name"):
        # Identifier markers need token/camel-case boundaries, not \b (which
        # treats '_' as a word character). Keep this local to test identities.
        tokens = re.findall(r"[A-Za-z_$][A-Za-z0-9_$]*", value)
        if any(any(part.lower() in ("todo", "tbd", "placeholder") for part in token.split("_"))
               or re.search(r"(?:TODO|TBD)(?=[A-Z_0-9]|$)|Placeholder(?=[A-Z_0-9]|$)", token)
               for token in tokens):
            return True
    candidate = value
    if context in ("signature", "signatures"):
        # Repeatedly reduce inner Java type arguments, including nested generics.
        generic = re.compile(r"(?<=[A-Za-z0-9_])<[A-Za-z_$][A-Za-z0-9_.$]*(?:\s*,\s*[A-Za-z_$][A-Za-z0-9_.$]*)*>")
        while True:
            reduced = generic.sub("", candidate)
            if reduced == candidate:
                break
            candidate = reduced
    if context in ("Run", "cleanup", "command", "test_commands", "rollback_entrypoints") and re.search(r"\bgo\s+(?:test|build)\b", candidate):
        # Only concrete relative recursive package arguments; '&& ...' stays bad.
        candidate = re.sub(r"(?<!\S)\./(?:[A-Za-z0-9_.-]+/)*\.\.\.(?=\s|$)", "GO_PACKAGES", candidate)
    return bool(re.search(r"\.\.\.|…|<[^>]+>", candidate))


def _exact_tool_version(tool, value):
    """Concrete release syntax per tool, never Maven SNAPSHOT/dynamic selectors.

    This checks release spelling, not provenance: materialization still records
    artifact checksums/digests and verifies the release against its registry.
    """
    if not isinstance(value, str):
        return False
    if re.fullmatch(r"sha256:[0-9a-f]{64}", value):
        return True
    if re.search(r"snapshot|nightly|latest|dev|main|master|changing|dynamic", value, re.I):
        return False
    name = re.sub(r"[\s_-]+", "", tool.lower())
    if name in ("gradle", "gradlewrapper", "protoc", "go", "golang"):
        core = r"v?\d+\.\d+(?:\.\d+)?"
    elif name in ("java", "jdk"):
        core = r"\d+(?:\.\d+\.\d+)?"
        return re.fullmatch(core + r"(?:\+\d+)?", value) is not None
    else:
        core = r"v?\d+\.\d+\.\d+"
    return re.fullmatch(core + r"(?:[-.](?:RC|M|alpha|beta)[.-]?\d+|\.(?:Final|RELEASE))?", value, re.I) is not None


_GO_ATOM = re.compile(
    r"(?P<space>[^\S\n]+)"
    r"|(?P<newline>\n)"
    r'|(?P<string>"(?:\\.|[^"\\\n])*"|`[^`]*`)'
    r"|(?P<comment>//[^\n]*|/\*.*?\*/)"
    r"|(?P<number>\d+(?:\.\d+)*)"
    r"|(?P<ident>[A-Za-z_][A-Za-z0-9_]*)"
    r"|(?P<punct>\.\.\.|:=|==|!=|<=|>=|&&|\|\||<-|\+\+|--|.)",
    re.S,
)


def _go_tokens(source):
    """Lex Go text into (kind, text); strings are atomic, comments are dropped.

    This is a lexer only. It deliberately does not parse statements, count
    ownership scopes or prove which callback owns a token.
    """
    tokens = []
    for match in _GO_ATOM.finditer(source):
        kind = match.lastgroup
        if kind not in ("space", "comment"):
            tokens.append((kind, match.group(0)))
    return tokens


def _go_string(token):
    """Decode a Go string token; None for any other token."""
    kind, text = token
    if kind != "string":
        return None
    if text.startswith("`"):
        return text[1:-1]
    try:
        return json.loads(text)
    except ValueError:
        return None


def _go_run_first_arguments(tokens, start=0):
    """Yield (index, first-argument tokens) for every `t.Run(` call."""
    for index in range(max(start, 2), len(tokens) - 3):
        if tokens[index] != ("ident", "Run") or tokens[index - 1] != ("punct", "."):
            continue
        if tokens[index - 2] != ("ident", "t") or tokens[index + 1] != ("punct", "("):
            continue
        depth, cursor, argument = 1, index + 2, []
        while cursor < len(tokens):
            kind, text = tokens[cursor]
            if (kind, text) in (("punct", "("), ("punct", "{")):
                depth += 1
            elif (kind, text) in (("punct", ")"), ("punct", "}")):
                depth -= 1
                if depth == 0:
                    break
            elif depth == 1 and (kind, text) == ("punct", ","):
                break
            if depth >= 1 and kind != "newline":
                argument.append(tokens[cursor])
            cursor += 1
        yield index, argument


def _go_run_binds(tokens, subtest, loop=None, field=None, start=0):
    """Accept exactly `Run("<subtest>",`, `Run(<loop>,` or `Run(<loop>.<field>,`."""
    for _, argument in _go_run_first_arguments(tokens, start):
        if field is None and loop is None:
            if len(argument) == 1 and _go_string(argument[0]) == subtest:
                return True
        elif field is None:
            if argument == [("ident", loop)]:
                return True
        elif argument == [("ident", loop), ("punct", "."), ("ident", field)]:
            return True
    return False


def _go_struct_fields(tokens, cursor):
    """Return (field names, index after the closing brace) for struct{...}."""
    if cursor >= len(tokens) or tokens[cursor] != ("punct", "{"):
        return None
    depth, fields, expect = 0, [], True
    while cursor < len(tokens):
        kind, text = tokens[cursor]
        if (kind, text) == ("punct", "{"):
            depth += 1
        elif (kind, text) == ("punct", "}"):
            depth -= 1
            if depth == 0:
                return fields, cursor + 1
        elif depth == 1:
            if expect and kind == "ident":
                fields.append(text)
                expect = False
            if (kind, text) in (("punct", ","), ("punct", ";"), ("newline", "\n")):
                expect = True
        cursor += 1
    return None


def _go_table_entries(tokens, cursor):
    """Return token slices of each top-level entry in a literal { ... }.

    Handles `[]struct{...}{{...}, {...}}` (each entry is a brace literal)
    and `[]string{"a", "b"}` (each entry is a comma-separated token run).
    """
    entries, depth, entry = [], 0, None
    while cursor < len(tokens):
        kind, text = tokens[cursor]
        if (kind, text) == ("punct", "{"):
            depth += 1
            entry = [] if depth == 2 else entry
        elif (kind, text) == ("punct", "}"):
            if depth == 2 and entry is not None:
                entries.append(entry)
                entry = None
            elif depth == 1 and entry is not None:
                entries.append(entry)
                entry = None
            depth -= 1
            if depth == 0:
                return entries
        elif depth == 1:
            if (kind, text) == ("punct", ","):
                if entry is not None:
                    entries.append(entry)
                    entry = None
            elif kind != "newline":
                entry = [] if entry is None else entry
                entry.append(tokens[cursor])
        elif depth == 2 and entry is not None and kind != "newline":
            entry.append(tokens[cursor])
        cursor += 1
    return None


def _go_entry_values(entry):
    """Split one table entry into comma-separated values."""
    values, current = [], []
    for token in entry:
        if token == ("punct", ","):
            values.append(current)
            current = []
        else:
            current.append(token)
    if current:
        values.append(current)
    return values


def _go_entry_field(entry, fields, subtest):
    """Return the literal name/Name field paired with the selector, if any.

    Keyed form must be exactly `name: "<selector>"` or `Name: "<selector>"`;
    positional form must be a lone string token at the declared name field
    index. Computed values, unrelated fields and non-name key fields never bind.
    """
    for position, value in enumerate(_go_entry_values(entry)):
        if (len(value) == 3 and value[0] in (("ident", "name"), ("ident", "Name"))
                and value[1] == ("punct", ":") and _go_string(value[2]) == subtest):
            return value[0][1]
        if (len(value) == 1 and position < len(fields) and fields[position] in ("name", "Name")
                and _go_string(value[0]) == subtest):
            return fields[position]
    return None


def _go_literal_table_binding(tokens, subtest):
    """Accept a literal table whose name entry is passed to `t.Run`.

    Supported forms only:
      * `[]struct{ name ... }{ ... }` with a keyed `name:`/`Name:` value or a
        positional value at the declared `name` field position; and
      * `[]string{"<selector>"}`.
    In both cases the table must be ranged and the loop variable (or its
    declared name field) must be the first argument of a `t.Run` call.
    """
    for index in range(len(tokens) - 3):
        if tokens[index] != ("punct", "[") or tokens[index + 1] != ("punct", "]"):
            continue
        if index < 2 or tokens[index - 1] not in (("punct", ":="), ("punct", "=")) or tokens[index - 2][0] != "ident":
            continue
        table = tokens[index - 2][1]
        cursor = index + 2
        if tokens[cursor:cursor + 1] == [("ident", "string")]:
            fields, cursor = None, cursor + 1
        elif tokens[cursor:cursor + 1] == [("ident", "struct")]:
            parsed = _go_struct_fields(tokens, cursor + 1)
            if parsed is None:
                continue
            fields, cursor = parsed
        else:
            continue
        if cursor >= len(tokens) or tokens[cursor] != ("punct", "{"):
            continue
        entries = _go_table_entries(tokens, cursor)
        if not entries:
            continue
        bound = None
        for entry in entries:
            bound = _go_entry_field(entry, fields or ["name"], subtest)
            if bound:
                break
        if bound is None:
            continue
        for offset in range(len(tokens) - 1):
            if tokens[offset] != ("ident", "range") or tokens[offset + 1] != ("ident", table):
                continue
            loop = _go_range_value(tokens, offset)
            if loop is not None and _go_run_binds(tokens, subtest, loop, None if fields is None else bound, start=offset):
                return True
    return False


def _go_range_value(tokens, offset):
    """Return the entry value variable of `for _, v := range <table>` at offset.

    A lone `for i := range` binds the slice index, never an entry value, so it
    is rejected here.
    """
    if offset < 4 or tokens[offset - 1] not in (("punct", ":="), ("punct", "=")):
        return None
    if tokens[offset - 3] != ("punct", ","):
        return None
    if tokens[offset - 2][0] != "ident" or tokens[offset - 4][0] != "ident":
        return None
    return tokens[offset - 2][1]


def _go_declarative_binding(source, parent, subtest=None):
    """Controller ruling: explicit accepted forms over the signature text.

    A subtest binds only through a direct `t.Run("<subtest>",` literal or a
    supported literal table entry iterated by `t.Run(<loop>.<name>, ...)`.
    Selectors occurring only in logs, assertions, comments or other string
    positions are rejected. No brace counting, scope skipping or AST
    ownership proof is performed.
    """
    tokens = _go_tokens(source)
    for index in range(len(tokens) - 2):
        if tokens[index] != ("ident", "func") or tokens[index + 1][0] != "ident" or tokens[index + 2] != ("punct", "("):
            continue
        if tokens[index + 1][1] != parent:
            continue
        depth, cursor, parameters = 0, index + 2, []
        while cursor < len(tokens):
            kind, text = tokens[cursor]
            if (kind, text) == ("punct", "("):
                depth += 1
            elif (kind, text) == ("punct", ")"):
                depth -= 1
                if depth == 0:
                    break
            elif depth == 1 and kind != "newline":
                parameters.append(text)
            cursor += 1
        if re.fullmatch(r"(?:[A-Za-z_][A-Za-z0-9_]*)?\*testing\.T", "".join(parameters)) is None:
            return False
        if subtest is None:
            return True
        return _go_run_binds(tokens, subtest) or _go_literal_table_binding(tokens, subtest)
    return False


_GO_WRAPPER = re.compile(r"(?:env(?:\s+[A-Za-z_][A-Za-z0-9_]*=\S*)+|time)\Z")


def _go_command_start(segment, index):
    """True when segment[index] begins a command, not an argument or string."""
    prefix = segment[:index]
    if not prefix:
        return True
    if all(re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*=.*", item) for item in prefix):
        return True
    # shlex has already unquoted each assignment; its value may contain spaces.
    # Do not rejoin tokens and mistake quoted GOFLAGS values for extra commands.
    if prefix[0] == "env" and len(prefix) > 1 and all(
            re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*=.*", item) for item in prefix[1:]):
        return True
    return _GO_WRAPPER.fullmatch(" ".join(prefix)) is not None


def _go_run_selector(command):
    """Read the -run argument of the actual `go test` command, never execute it.

    Exactly one `go test` invocation is accepted, at command position or after
    env assignments / `env VAR=...` / `time` prefixes. It must carry exactly
    one `-run`/`--run` argument (separate or `=` form); a dangling flag with no
    value rejects the binding. Flags of other commands in the same shell line
    (printf, tee, comments, later segments) never bind.
    """
    try:
        lexer = shlex.shlex(command, posix=True, punctuation_chars=";&|")
        lexer.whitespace_split = True
        lexer.commenters = "#"
        tokens = list(lexer)
    except ValueError:
        return None
    invocations, segment = [], []
    for token in tokens + [";"]:
        if token in (";", "&", "|", "&&", "||"):
            for index in range(len(segment) - 1):
                if (segment[index] == "go" and segment[index + 1] == "test"
                        and _go_command_start(segment, index)):
                    invocations.append(segment[index + 2:])
            segment = []
        else:
            segment.append(token)
    if len(invocations) != 1:
        return None
    selectors = []
    for offset, candidate in enumerate(invocations[0]):
        if candidate in ("-run", "--run"):
            if offset + 1 >= len(invocations[0]):
                return None
            selectors.append(invocations[0][offset + 1])
        elif candidate.startswith("-run="):
            selectors.append(candidate[5:])
        elif candidate.startswith("--run="):
            selectors.append(candidate[6:])
    return selectors[0] if len(selectors) == 1 else None


def _census_listing(census):
    """The frozen tree as the digest binds it: one `blob-id  path` line per file.

    The blob id comes from the frozen commit itself, so the digest is a
    property of that tree and not of this checkout. The working tree is
    compared to it separately, which is what makes drift visible. Paths sort by
    UTF-8 bytes, matching the schema/proto collection, so the digest does not
    depend on locale or on git's ordering.
    """
    return "".join(f"{blob}  {name}\n" for name, blob in
                   sorted(census, key=lambda row: row[0].encode("utf-8")))


def validate_materialized_plan(plan, repo):
    """Read-only local preflight; never runs plan commands or approves evidence.

    The ledger is separate from the unchanged Freeze Manifest schema. Protect
    the full tracked R4 snapshot, compare bytes to the git object AND working
    tree, and reject unsafe paths (including symlinks) before reading files.
    This is not a compiler/SQL compatibility engine or GitHub merge oracle.
    """
    errors = []
    repo = Path(repo).resolve()

    def error(message):
        errors.append(f"materialized plan: {message}")

    def nonblank(value):
        return isinstance(value, str) and bool(value.strip())

    def strings(value):
        return isinstance(value, list) and bool(value) and all(nonblank(item) for item in value)

    def safe_path(value):
        if not nonblank(value) or "\n" in value or "\r" in value or "\x00" in value or "\\" in value or any(c in value for c in "*?[]"):
            error(f"path must be a concrete relative file: {value!r}"); return None
        relative = Path(value)
        if relative.is_absolute() or any(part in (".", "..") for part in value.split("/")) or value != relative.as_posix():
            error(f"unsafe path: {value!r}"); return None
        path = repo / relative
        if any(parent.is_symlink() for parent in (path, *path.parents) if parent != repo and repo in parent.parents):
            error(f"symlink path forbidden: {value}"); return None
        if repo not in path.resolve().parents:
            error(f"path escapes repo: {value}"); return None
        return path

    def git(*args):
        try:
            result = subprocess.run(["git", "-C", str(repo), *args], capture_output=True)
            if result.returncode:
                return None
            return result.stdout
        except OSError:
            return None

    def checksum(raw):
        return hashlib.sha256(raw).hexdigest()

    def read_file(value):
        path = safe_path(value)
        if path is None:
            return None
        try:
            return path.read_bytes()
        except OSError:
            error(f"real file missing/unreadable: {value}"); return None

    if not isinstance(plan, dict):
        return ["materialized plan: ledger must be an object"]

    def scan(value, context=None):
        if isinstance(value, str) and _has_plan_placeholder(value, context):
            error(f"placeholder remains: {value}")
        elif isinstance(value, dict):
            for key, child in value.items():
                scan(key); scan(child, key)
        elif isinstance(value, list):
            for child in value:
                scan(child, context)
    scan(plan)
    raw = read_file(plan.get("manifest_path"))
    manifest = None
    if raw is not None:
        if plan.get("manifest_sha256") != checksum(raw):
            error("manifest_sha256 drift")
        try:
            manifest, parse_errors = _review_json(Path(plan["manifest_path"]), raw.decode("utf-8"))
            errors.extend(parse_errors)
        except UnicodeError:
            error("Manifest must be UTF-8 JSON")
    if manifest is not None:
        # known_limits and rollback_entrypoints are prose that quotes real
        # commands verbatim: a rollback like `seckillctl end -activity=<id>`
        # uses a metavariable because the id is supplied at run time, and a
        # limit may quote the package pattern `./services/mall-seckill/...` a
        # command actually took. Neither is an unfilled binding, so those two
        # fields are exempt. Every binding-bearing field — topics, groups,
        # digests, checksums, commands, results — is still scanned.
        scan({k: v for k, v in manifest.items()
              if k not in ("known_limits", "rollback_entrypoints")})
        # Validate the instance fields without modifying or extending Task 2's
        # schema. Runtime truth/signoff still require an independent reviewer.
        if set(manifest) != set(MANIFEST_TYPES):
            error("Freeze Manifest fields must match schema: " + ", ".join(sorted(set(manifest) ^ set(MANIFEST_TYPES))))
        for field in ("schema_sha256", "proto_sha256", "go_sum_sha256"):
            if not isinstance(manifest.get(field), str) or not re.fullmatch(r"[0-9a-f]{64}", manifest[field]):
                error(f"Freeze Manifest {field} invalid checksum")
        images = manifest.get("docker_image_digests")
        if not isinstance(images, dict) or not images or any(not nonblank(key) or not isinstance(value, str) or not re.fullmatch(r"sha256:[0-9a-f]{64}", value) for key, value in images.items()):
            error("Freeze Manifest docker_image_digests require exact digests")
        for field in ("kafka_topics", "rocketmq_topics", "consumer_groups", "test_commands", "known_limits", "rollback_entrypoints"):
            if not strings(manifest.get(field)):
                error(f"Freeze Manifest {field} requires nonempty entries")
            elif field in ("kafka_topics", "rocketmq_topics", "consumer_groups", "test_commands") and len(set(manifest[field])) != len(manifest[field]):
                error(f"Freeze Manifest {field} requires unique entries")
        results = manifest.get("test_results")
        if not isinstance(results, list) or not results:
            error("Freeze Manifest test_results require PASS evidence"); results = []
        commands = []
        for result in results:
            if not isinstance(result, dict):
                error("Freeze Manifest test_results must be objects"); continue
            # FAIL/NOT_RUN/UNVERIFIED are legal, honest outcomes the schema
            # enumerates. The rule is that the status and exit code agree and
            # that the result says what it did not verify — not that every
            # result passed. Demanding PASS everywhere would force the
            # collector to drop evidence or lie about it.
            status, code = result.get("status"), result.get("exit_code")
            consistent = ((status == "PASS" and code == 0)
                          or (status == "FAIL" and type(code) is int and code != 0)
                          or (status in ("NOT_RUN", "UNVERIFIED") and (code is None or type(code) is int)))
            if (set(result) != {"command", "exit_code", "status", "evidence_paths", "unverified"}
                    or not nonblank(result.get("command"))
                    or not consistent
                    or not strings(result.get("evidence_paths"))
                    or not strings(result.get("unverified"))):
                error("Freeze Manifest test_results require a status consistent with its exit code and explicit evidence/unverified")
            commands.append(result.get("command"))
        if commands != manifest.get("test_commands"):
            error("Freeze Manifest test_results must correspond to test_commands in order")
    sha = plan.get("r4_base_sha")
    valid_sha = isinstance(sha, str) and re.fullmatch(r"[0-9a-f]{40}", sha) is not None
    if not valid_sha or git("merge-base", "--is-ancestor", sha, "HEAD") is None:
        error("non-ancestor/invalid r4_base_sha")
    if manifest is None or manifest.get("git_sha") != sha:
        error("r4_base_sha must equal Manifest.git_sha")
    census_raw = git("ls-tree", "-r", "-z", sha) if valid_sha else None
    census = []
    try:
        for entry in (census_raw.decode("utf-8").rstrip("\0").split("\0") if census_raw else []):
            meta, name = entry.split("\t", 1)
            census.append((name, meta.split()[2]))
    except (UnicodeError, ValueError, IndexError):
        census = []; error("R4-owned paths must be UTF-8")
    # A manifest cannot be part of the census it defines. Once committed,
    # re-freezing changes its bytes, so the next manifest would record the
    # PREVIOUS manifest's hash and then fail against itself — making the freeze
    # impossible to repeat. Exclude the manifest's own path on both sides.
    manifest_path = plan.get("manifest_path")
    if isinstance(manifest_path, str) and manifest_path:
        census = [(name, blob) for name, blob in census if name != manifest_path]
    # The census is not carried in the plan: the git object at r4_base_sha is
    # the authority, and every tracked file there must be unchanged in the
    # working tree. The digest binds the exact set, so a plan cannot quietly
    # narrow the check to a few files.
    owned = dict(census)
    if plan.get("r4_owned_hashes") is not None:
        error("r4_owned_hashes must be the census digest, not an embedded map")
    expected_digest = plan.get("r4_owned_digest")
    if not isinstance(expected_digest, str) or not re.fullmatch(r"[0-9a-f]{64}", expected_digest):
        error("r4_owned_digest requires the full census digest")
    elif checksum(_census_listing(census).encode("utf-8")) != expected_digest:
        error("R4-owned census drift: digest does not cover the frozen tree")
    # One diff against the frozen commit, not 17k file reads: it reports a
    # changed, deleted, added or mode-swapped file (a symlink is a mode change
    # git tracks), and it is the same comparison the freeze itself makes.
    # `--no-renames` is load-bearing: with rename detection on, a staged rename
    # is reported as its new path alone, so the frozen path would drop out of
    # the listing below and its drift would go unreported.
    changed = git("diff", "--name-only", "--no-renames", "-z", sha, "--") if valid_sha else None
    try:
        changed_names = set(changed.decode("utf-8").rstrip("\0").split("\0")) if changed else set()
    except UnicodeError:
        changed_names = set(); error("R4-owned paths must be UTF-8")
    changed_names.discard(manifest_path)
    for name, _ in census:
        if name in changed_names:
            error(f"R4-owned hash drift: {name}")
    for field, manifest_field in (("schema_files", "schema_sha256"), ("proto_files", "proto_sha256")):
        files = plan.get(field)
        if not strings(files) or len(set(files)) != len(files):
            error(f"{field} requires nonempty unique paths"); continue
        listing = []
        for name in sorted(files, key=lambda name: name.encode("utf-8")):
            content = read_file(name)
            if name not in owned:
                error(f"{field} path not R4-owned: {name}")
            if content is not None:
                listing.append(checksum(content) + "  " + name + "\n")
        if manifest is None or checksum("".join(listing).encode("utf-8")) != manifest.get(manifest_field):
            error(f"{field} / Manifest.{manifest_field} drift")
    go_sum = read_file("go.sum")
    if go_sum is None or manifest is None or checksum(go_sum) != manifest.get("go_sum_sha256"):
        error("Manifest.go_sum_sha256 drift")
    versions = plan.get("versions")
    if not isinstance(versions, dict) or not versions:
        error("versions require exact pins")
    else:
        for key in ("Spring Boot", "MyBatis", "Flyway", "RocketMQ"):
            if key not in versions:
                error(f"versions missing {key}")
        for key, value in versions.items():
            if not nonblank(key) or not _exact_tool_version(key, value):
                error(f"versions require exact pin for {key}")
    tasks = plan.get("tasks")
    if not isinstance(tasks, list) or not tasks:
        error("tasks require bindings"); tasks = []
    task_ids = set()
    test_names = set()
    for task in tasks:
        if not isinstance(task, dict):
            error("task must be object"); continue
        identifier = task.get("id")
        if not nonblank(identifier) or identifier in task_ids:
            error("task id requires unique nonempty value")
        else:
            task_ids.add(identifier)
        files = task.get("files")
        fixtures = task.get("fixtures")
        file_actions = {}
        for label, rows in (("files", files), ("fixtures", fixtures)):
            if not isinstance(rows, list) or not rows:
                error(f"{label} requires real file bindings"); continue
            for row in rows:
                if not isinstance(row, dict):
                    error(f"{label} row must be object"); continue
                name, action = row.get("path"), row.get("action")
                path = safe_path(name)
                if path is None:
                    continue
                if action == "create":
                    if path.exists() or not path.parent.is_dir():
                        error(f"create path must be new with real parent: {name}")
                elif action in ("read", "edit"):
                    read_file(name)
                else:
                    error(f"{label} action must be read/edit/create")
                if label == "files":
                    if name in file_actions:
                        error(f"duplicate files binding: {name}")
                    file_actions[name] = action
        if not strings(task.get("signatures")):
            error("signatures require exact bindings")
        numbers = task.get("field_numbers")
        if not isinstance(numbers, dict) or any(not nonblank(k) or type(v) is not int or v < 1 or v > 536870911 or 19000 <= v <= 19999 for k, v in numbers.items()) or len(set(numbers.values())) != len(numbers):
            error("field_numbers require unique valid Proto numbers (empty for non-Proto)")
        test = task.get("test")
        if not isinstance(test, dict):
            error("test requires path/class/method"); test = {}
        for field in ("class", "method"):
            if not nonblank(test.get(field)) or re.search(r"\s", test.get(field, "")):
                error(f"test {field} requires exact name")
        test_path = test.get("path")
        symbols = test.get("symbols")
        valid_symbols = (isinstance(symbols, dict) and set(symbols) == {"class", "method"}
                         and all(value in ("existing", "planned") for value in symbols.values()))
        if not valid_symbols:
            error("test symbols require explicit existing/planned class and method")
            symbols = {"class": "existing", "method": "existing"}
        go_binding = ("parent_function" in test or "subtest_selector" in test
                      or (nonblank(test_path) and test_path.endswith(".go"))
                      or (nonblank(test.get("method")) and test["method"].startswith("Test") and "/" in test["method"]))
        parent, subtest, selector = None, None, None
        if go_binding:
            parent = test.get("parent_function")
            subtest = test.get("subtest_selector")
            if not nonblank(parent) or re.fullmatch(r"Test[A-Za-z0-9_]+", parent) is None:
                error("test parent_function must explicitly name Go Test function")
            elif "subtest_selector" in test and (not nonblank(subtest) or re.search(r"\s", subtest)):
                error("test subtest_selector must be an exact literal name")
            else:
                selector = parent + ("/" + subtest if subtest is not None else "")
                if test.get("method") != selector:
                    error("test parent_function/subtest_selector must equal method selector")
        if not nonblank(test_path) or test_path not in file_actions:
            error("test path must bind real file or explicit create in task files")
        else:
            action = file_actions[test_path]
            test_raw = read_file(test_path) if action != "create" else None
            for field in ("class", "method"):
                if symbols[field] == "existing":
                    present = test_raw is not None and nonblank(test.get(field))
                    if present:
                        if field == "method" and go_binding:
                            present = selector is not None and _go_declarative_binding(test_raw.decode("utf-8", errors="replace"), parent, subtest)
                        else:
                            present = test[field].encode("utf-8") in test_raw
                    if action == "create" or not present:
                        error(f"test {field} not present in real file")
                elif action not in ("edit", "create"):
                    error(f"planned test {field} requires edit/create file action")
        if "planned" in symbols.values():
            signature = test.get("signature")
            method = test.get("method")
            matches = nonblank(signature) and nonblank(method)
            if matches:
                matches = ((selector is not None and _go_declarative_binding(signature, parent, subtest)) if go_binding else
                           re.search(r"(?<![A-Za-z0-9_$])" + re.escape(method) + r"\s*\([^)]*\)", signature) is not None)
            if not matches:
                error("planned test signature must bind declaration and exact method/subtest selector")
            assertions = test.get("assertions")
            if not isinstance(assertions, list) or not assertions or any(
                    not isinstance(row, dict) or set(row) != {"expression", "expected"}
                    or not nonblank(row.get("expression")) or not nonblank(row.get("expected"))
                    for row in assertions):
                error("planned test assertions require exact expression and expected value")
        test_name = f"{test.get('class')}.{test.get('method')}"
        test_names.add((identifier if nonblank(identifier) else "", test_name))
        if not strings(task.get("prerequisites")):
            error("prerequisites require concrete isolated services or explicit no-service condition")
        if not nonblank(task.get("cleanup")):
            error("cleanup requires exact command")
        steps = task.get("steps")
        phases = set()
        if not isinstance(steps, list) or not steps:
            error("steps require RED/GREEN with Run"); steps = []
        for step in steps:
            if not isinstance(step, dict):
                error("step must be object"); continue
            phase = step.get("phase")
            if isinstance(phase, str):
                phases.add(phase)
            if not nonblank(step.get("Run")):
                error(f"{phase} requires Run command")
            elif phase in ("RED", "GREEN"):
                selects_test = (_go_run_selector(step["Run"]) == selector and selector is not None if go_binding
                                else nonblank(test.get("method")) and test["method"] in step["Run"])
                if not selects_test:
                    error(f"{phase} Run must select exact test method/-run selector")
            if not nonblank(step.get("expected")):
                error(f"{phase} expected result required")
        if not {"RED", "GREEN"} <= phases:
            error("RED/GREEN stages with Run required")
    reviews = plan.get("review_focus")
    if not isinstance(reviews, list) or not reviews:
        error("Review Focus requires owner rows"); reviews = []
    for review in reviews:
        if not isinstance(review, dict):
            error("Review Focus row requires owner/case/test"); continue
        owner = review.get("owner")
        if not nonblank(owner) or owner not in task_ids:
            error("Review Focus owner must bind existing task")
        if not nonblank(review.get("case")) or not nonblank(owner) or not nonblank(review.get("test")) or (owner, review["test"]) not in test_names:
            error("Review Focus requires case and exact owned test")
    if plan.get("format") == "post-r4-plan/v1":
        try:
            try:
                from tools.verify import post_r4_plan_materializer as binder
            except ModuleNotFoundError:
                import post_r4_plan_materializer as binder
            binder.ownership_rows(plan)
        except (ValueError, TypeError, KeyError) as exc:
            error(f"Review Focus ownership: {exc}")
    return errors


def _ownership_schema_errors(path, text):
    """Closed offline Task 8 schema contract, not a general JSON Schema engine."""
    schema, errors = _review_json(path, text)
    if schema is None:
        return errors
    columns = ("focus_case", "task", "exact_test_path", "exact_test_name", "command")
    item = schema.get("items")
    if (schema.get("$schema") != "https://json-schema.org/draft/2020-12/schema"
            or schema.get("type") != "array" or schema.get("minItems") != 1
            or schema.get("uniqueItems") is not True or not isinstance(item, dict)):
        return errors + [f"{path}: ownership schema requires nonempty unique array contract"]
    props = item.get("properties")
    if (item.get("type") != "object" or item.get("additionalProperties") is not False
            or item.get("required") != list(columns) or not isinstance(props, dict)
            or set(props) != set(columns)):
        errors.append(f"{path}: ownership schema requires closed five-column rows")
    if isinstance(props, dict):
        for column in columns:
            if not _nonblank_rule(props.get(column)):
                errors.append(f"{path}: ownership schema requires nonblank {column}")
    allowed_root = {"$schema", "title", "description", "type", "minItems", "uniqueItems", "items"}
    allowed_item = {"type", "additionalProperties", "required", "properties"}
    if set(schema) - allowed_root or set(item) - allowed_item:
        errors.append(f"{path}: ownership schema forbids bypass/prefill keywords")
    if isinstance(props, dict) and any(not isinstance(rule, dict) or set(rule) != {"type", "minLength", "pattern"} for rule in props.values()):
        errors.append(f"{path}: ownership schema forbids nonblank rule bypass/prefill")
    return errors


def _post_r4_markdown_errors(path, text):
    # The template document is a specification, not a plan: its ```post-r4-plan
    # block is an illustrative skeleton pinned by ENGINEERING_POLICIES, so it is
    # not run through the template-status/binding gate. Any other Markdown that
    # carries the fence is a plan and must pass that gate.
    if path.name == "post-r4-plan-template.md":
        return []
    # Narrow explicit dispatch: legacy Markdown/R4-gate checks still run.
    # Import lazily to avoid a cycle when the materializer reuses this module.
    if not any(lang == "post-r4-plan" for _, _, lang in _lines(text)):
        return []
    try:
        try:
            from tools.verify import post_r4_plan_materializer as binder
        except ModuleNotFoundError:
            import post_r4_plan_materializer as binder
        if re.search(r"PLAN STATUS:\s*POST-R4 MATERIALIZED", text):
            return binder.bound_markdown_errors(path, text)
        node = binder.read_block(path, text, "post-r4-plan")
        return binder.template_status_errors(path, text, node)
    except ValueError as exc:
        return [f"{path}: {exc}"]


def validate_documents(paths: list[Path]) -> list[str]:
    """Return all structure/read errors, without modifying any input file."""
    if not paths:
        return ["no documents supplied"]
    errors = []
    documents = []
    for path in paths:
        try:
            text = path.read_text(encoding="utf-8")
        except (OSError, UnicodeError) as exc:
            errors.append(f"{path}: cannot read document: {exc}")
            continue
        documents.append((path, text))
        if _analytics_location(path):
            continue  # The complete same-root semantic bundle is checked below.
        if path.name == "review-focus-ownership.schema.json":
            errors.extend(_ownership_schema_errors(path, text))
        elif path.name == "r4-freeze-manifest.schema.json":
            errors.extend(_manifest_schema_errors(path, text))
        elif _contract_document(path) and path.name != "README.md":
            if path.name.endswith(".proto.txt"):
                errors.extend(_proto_draft_errors(path, text))
            elif path.name == "async-envelope.schema.json":
                errors.extend(_envelope_schema_errors(path, text))
            else:
                errors.extend(_binding_example_errors(path, text))
        else:
            errors.extend(_document_errors(path, text))
            errors.extend(_migration_document_errors(path, text))
            errors.extend(_domain_document_errors(path, text))
            errors.extend(_engineering_document_errors(path, text))
            errors.extend(_post_r4_markdown_errors(path, text))
            if _contract_document(path):
                errors.extend(_contract_readme_errors(path, text))
    supplied = dict(documents)
    roots = {_analytics_location(path)[0] for path in paths if _analytics_location(path)}
    for root in sorted(roots):
        errors.extend(_analytics_bundle_errors(root, supplied))
    errors.extend(_normative_conflict_errors(documents))
    return errors


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("paths", metavar="FILE", type=Path, nargs="*")
    parser.add_argument("--materialized-plan", type=Path)
    parser.add_argument("--repo", type=Path)
    args = parser.parse_args(argv)
    if args.materialized_plan:
        if args.paths or args.repo is None:
            parser.error("--materialized-plan requires --repo and no document FILE arguments")
        try:
            text = args.materialized_plan.read_text(encoding="utf-8")
            if args.materialized_plan.suffix == ".md":
                try:
                    from tools.verify import post_r4_plan_materializer as binder
                except ModuleNotFoundError:
                    import post_r4_plan_materializer as binder
                errors = validate_documents([args.materialized_plan])
                node = binder.read_block(args.materialized_plan, text, "post-r4-plan")
                errors.extend(binder.bound_markdown_errors(args.materialized_plan, text))
            else:
                node, errors = _review_json(args.materialized_plan, text)
        except (OSError, UnicodeError, ValueError) as exc:
            node, errors = None, [f"{args.materialized_plan}: cannot read ledger: {exc}"]
        if node is not None:
            errors.extend(validate_materialized_plan(node, args.repo))
    else:
        if not args.paths:
            parser.error("at least one document FILE or --materialized-plan is required")
        if args.repo is not None:
            parser.error("--repo requires --materialized-plan")
        errors = validate_documents(args.paths)
    if errors:
        for error in errors:
            print(error, file=sys.stderr)
        return 1
    if args.materialized_plan:
        print("materialized plan: local preflight PASS (not runtime acceptance)")
    else:
        print(f"platform plan documents: {len(args.paths)} validated")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
