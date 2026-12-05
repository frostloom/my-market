# my-market 根 Makefile
#
# proto 代码生成走纯 Go 工具链（本机无 protoc/buf，免 brew 安装）：
#   - 编译器：buf（自带 protobuf 编译器与 well-known types，无需 protoc 二进制）
#   - 插件：protoc-gen-go、protoc-gen-go-grpc
# 三者均 `go install` 到 $(GOBIN)。需要时可把下方的 *_VERSION 固定为具体 tag
# （如 v1.36.10）以获得完全可复现的生成物。
#
# 用法：make proto
# 输入：proto/mall/v1/*.proto（buf.yaml 即在该目录）
# 输出：services/mall-gen/mallv1/*.pb.go（生成物入库，构建不依赖本目标）

GO ?= go
BIN_DIR := $(shell $(GO) env GOPATH)/bin

BUF_VERSION ?= latest
PROTOC_GEN_GO_VERSION ?= latest
PROTOC_GEN_GO_GRPC_VERSION ?= latest

BUF := $(BIN_DIR)/buf
PROTOC_GEN_GO := $(BIN_DIR)/protoc-gen-go
PROTOC_GEN_GO_GRPC := $(BIN_DIR)/protoc-gen-go-grpc

.PHONY: proto proto-billing proto-tools

# 生成 mall v1 的 Go 代码（消息 + gRPC stub）
proto: $(BUF) $(PROTOC_GEN_GO) $(PROTOC_GEN_GO_GRPC)
	PATH="$(BIN_DIR):$$PATH" $(BUF) generate proto/mall/v1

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

.PHONY: verify-platform-plans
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
