# my-market 根 Makefile
#
# proto 代码生成走纯 Go 工具链（本机无 protoc/buf，免 brew 安装）：
#   - 编译器：buf（自带 protobuf 编译器与 well-known types，无需 protoc 二进制）
#   - 插件：protoc-gen-go、protoc-gen-go-grpc
# 三者均 `go install` 到 $(GOBIN)，版本在下方固定（禁止 latest）。
#
# 用法：make proto / make proto-check
# 输入：contracts/proto/{common,commerce}/*.proto
# 配置：contracts/buf.yaml（lint/breaking）、contracts/buf.gen.yaml（输出）
# 输出：gen/go/commerce/*.pb.go（生成物入库，构建不依赖本目标）

GO ?= go
BIN_DIR := $(shell $(GO) env GOPATH)/bin

# 版本固定：生成物入库，两个开发者用不同版本重新生成会产出不同字节，
# 漂移就藏在"都能编译"里。升级这三个值要同时重生成并跑 make proto-check。
#
# 这里的值必须与 gen/go 的生成头一致：contractcheck 会读取生成头里的
# `protoc-gen-go vX` / `protoc-gen-go-grpc vX` 并和这三行比对。提交时的树是
# 用 v1.36.12 / v1.6.2 生成的，所以 pin 也随之对齐；v1.36.10 / v1.5.1 生成
# 的字节只差版本注释行，但那正是漂移检测要抓的东西。
BUF_VERSION ?= v1.47.2
PROTOC_GEN_GO_VERSION ?= v1.36.12
PROTOC_GEN_GO_GRPC_VERSION ?= v1.6.2

BUF := $(BIN_DIR)/buf
PROTOC_GEN_GO := $(BIN_DIR)/protoc-gen-go
PROTOC_GEN_GO_GRPC := $(BIN_DIR)/protoc-gen-go-grpc

.PHONY: proto proto-billing proto-tools proto-check

# 生成商城契约的 Go 代码（消息 + gRPC stub）。契约源在 contracts/proto，
# 生成配置在 contracts/buf.gen.yaml，输出到仓库根 gen/go。
#
# 从仓库根运行：contracts/buf.gen.yaml 的 `out: gen/go` 由 buf 相对 CWD 解析，
# 所以 `cd contracts && buf generate` 会把产物写到 contracts/gen/go —— 那是
# 一个没人构建、也没人比对的目录，生成看起来成功、树却从未更新。根 buf.yaml
# 与根 buf.gen.yaml 指向同一模块，从根运行才落到真正的 gen/go。
proto: $(BUF) $(PROTOC_GEN_GO) $(PROTOC_GEN_GO_GRPC)
	PATH="$(BIN_DIR):$$PATH" $(BUF) generate --template buf.gen.yaml

# 生成漂移检查：重新生成并逐字节比对，不改工作树。RED/GREEN 由
# tools/contractcheck 覆盖（它在临时目录生成后比对）。
proto-check: $(BUF) $(PROTOC_GEN_GO) $(PROTOC_GEN_GO_GRPC)
	$(GO) test ./tools/contractcheck -run TestContractsAreTheSingleSource -count=1

# 生成 billing v1 的 Go 代码（R2.7 起生成配置在 pkg/proto/buf.gen.yaml，
# 原 services/ai-gateway/Makefile + buf.gen.yaml 并入此处）
proto-billing: $(BUF) $(PROTOC_GEN_GO) $(PROTOC_GEN_GO_GRPC)
	cd pkg/proto && PATH="$(BIN_DIR):$$PATH" $(BUF) generate .

# 显式安装/升级全部生成工具
proto-tools: $(BUF) $(PROTOC_GEN_GO) $(PROTOC_GEN_GO_GRPC)

$(BUF):
	GOBIN=$(BIN_DIR) $(GO) install github.com/bufbuild/buf/cmd/buf@$(BUF_VERSION)

$(PROTOC_GEN_GO):
	GOBIN=$(BIN_DIR) $(GO) install google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO_VERSION)

$(PROTOC_GEN_GO_GRPC):
	GOBIN=$(BIN_DIR) $(GO) install google.golang.org/grpc/cmd/protoc-gen-go-grpc@$(PROTOC_GEN_GO_GRPC_VERSION)

# R4 Freeze Manifest。collector 拒绝脏工作树，所以先提交再运行。
# 测试结果必须来自实际观测（observed-results.json），collector 不会自己跑测试。
.PHONY: freeze-r4
freeze-r4:
	$(GO) run ./tools/freeze-r4 \
		--output docs/evidence/r4-freeze/manifest.json \
		--results docs/evidence/r4-freeze/observed-results.json

# 图集把 12 张页共用的运行时/字体/样式只存一份；重新生成后若又内联回去，
# 文件会悄悄涨回 14.6 MiB，这个检查让它在 CI 里红而不是在评审时才发现。
.PHONY: atlas-check
atlas-check:
	python3 tools/atlas-dedupe.py --check docs/architecture/my-market-final-atlas.html

.PHONY: verify-platform-plans kind-live-acceptance
verify-platform-plans:
	python3 -m unittest tools.verify.tests.test_post_r4_plan_materializer -v
	python3 -m unittest tools.verify.tests.test_platform_plan_docs -v
	python3 tools/verify/platform_plan_docs.py "docs/superpowers/plans/2026-12-01-R4前设计与验收准备.md" "docs/architecture/migrations/R4-rocketmq-merge-gate.md" "docs/architecture/migrations/r4-freeze-manifest.schema.json" "docs/architecture/migrations/existing-assets-preservation.md" "docs/architecture/migrations/path-move-checklist.md" "docs/specs/identity-workspace-model.md" "docs/specs/commerce-aggregate-model.md" "docs/specs/state-machines.md" "docs/specs/authorization-matrix.md" "docs/contracts/README.md" "docs/contracts/principal-context.proto.txt" "docs/contracts/commerce-boundaries.proto.txt" "docs/contracts/async-envelope.schema.json" "docs/contracts/bindings.kafka.yaml.example" "docs/contracts/bindings.rocketmq.yaml.example" "analytics/contracts/event-catalog.yaml" "analytics/semantics/metrics/v1.yaml" "analytics/semantics/dimensions/v1.yaml" "analytics/semantics/attribution/v1.yaml" "analytics/quality/rules.yaml" "docs/architecture/build/java-build-standard.md" "docs/architecture/build/frontend-workspace-standard.md" "docs/architecture/build/kustomize-standard.md" "docs/architecture/testing/test-pyramid.md" "docs/architecture/planning/post-r4-plan-template.md" "docs/architecture/planning/review-focus-ownership.schema.json"

# --- Java / 前端 polyglot 根工程 -------------------------------------------
# 工具版本固定在 gradle/libs.versions.toml 与 gradle-wrapper.properties；
# buildcheck 断言没有 latest、版本范围或动态解析。

.PHONY: build-check
build-check:
	go test ./tools/buildcheck -count=1 -v

.PHONY: gradle-projects
gradle-projects:
	./gradlew projects

.PHONY: polyglot-verify
polyglot-verify: build-check gradle-projects

# Builds the two Java images, applies deploy/kustomize/overlays/kind-live to a
# disposable Kind cluster and runs TestLocalAcceptanceGapsLive.
kind-live-acceptance:
	bash scripts/kind-live-acceptance.sh
