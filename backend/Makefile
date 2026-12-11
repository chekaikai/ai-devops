# DevOps 平台后端工程规范基线。
#
# 常用命令：
#   make check      # fmt + lint + vet + test 全量校验（提交前跑一次）
#   make build      # 编译 server / seed-admin 到 bin/
#   make test-race  # 带竞态检测跑全部测试
#
# 依赖：Go 1.21+；make lint 需要 staticcheck（golangci 未配置时用单个工具）。
# 安装：go install honnef.co/go/tools/cmd/staticcheck@latest

GO       ?= go
BIN_DIR  := bin
SERVER   := $(BIN_DIR)/server
SEED     := $(BIN_DIR)/seed-admin

.PHONY: fmt lint vet test test-race build check clean

## fmt: 检查代码格式（gofmt 不满足即失败）
fmt:
	@files=$$(gofmt -l internal cmd); \
	if [ -n "$$files" ]; then \
		echo "以下文件未格式化:"; echo "$$files"; \
		echo "请运行 gofmt -w 修复。"; exit 1; \
	fi
	@echo "fmt: OK"

## lint: 静态检查（依赖 staticcheck）
lint:
	@if ! command -v staticcheck >/dev/null 2>&1; then \
		echo "staticcheck 未安装，请先执行: $(GO) install honnef.co/go/tools/cmd/staticcheck@latest"; \
		exit 1; \
	fi
	staticcheck ./...
	@echo "lint: OK"

vet:
	$(GO) vet ./...
	@echo "vet: OK"

test:
	$(GO) test ./...
	@echo "test: OK"

## test-race: 竞态检测（CI 或改动并发代码后跑一次）
test-race:
	$(GO) test -race ./...
	@echo "test-race: OK"

build:
	@mkdir -p $(BIN_DIR)
	$(GO) build -trimpath -ldflags="-s -w" -o $(SERVER) ./cmd/server
	$(GO) build -trimpath -ldflags="-s -w" -o $(SEED) ./cmd/seed-admin
	@echo "build: $(SERVER) $(SEED)"

## check: 提交前的全量校验
check: fmt lint vet test
	@echo "check: 全部通过"

clean:
	rm -rf $(BIN_DIR)
