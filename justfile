# Standard Agent Workflow Entrypoint — ai-station-desktop
set shell := ["bash", "-euo", "pipefail", "-c"]

default:
    @just --list

status:
    git status -sb

# 改完 config/*.example.json 后把样例同步进 daemon 的内嵌资源
sync-assets:
    cp config/config.example.json daemon/internal/settings/assets/config.example.json
    cp config/links.example.json daemon/internal/settings/assets/links.example.json
    @echo "✅ 内嵌样例已同步"

# 改完 recipes/*.json 与 agents/*.json 后把配方同步进 daemon 的内嵌资源
# （`stack plan` 读的是内嵌这份；只 cp 不删，所以删掉的配方要自己从 assets 里删）
sync-recipes:
    cp recipes/*.json daemon/internal/stack/assets/recipes/
    cp recipes/stacks/*.json daemon/internal/stack/assets/recipes/stacks/
    cp agents/*.json daemon/internal/agents/assets/
    cp templates/kb/README.md daemon/internal/stack/assets/templates/kb/README.md
    @echo "✅ 装配配方与 agent 配置已同步"

# 仓库样例是唯一真源；内嵌副本必须一致，否则二进制里的模板会和文档分叉
check-assets:
    python3 scripts/check-examples.py

# 单二进制静态分发（ARCHITECTURE §6.5）：零运行时依赖，直接丢到任意 Linux
release-daemon:
    cd daemon && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=$(git describe --tags --always)" -o ../dist-bin/ai-stationd-linux-amd64 .
    cd daemon && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w -X main.version=$(git describe --tags --always)" -o ../dist-bin/ai-stationd-linux-arm64 .
    @ls -lh dist-bin/

# 一键引导脚本的语法与 shellcheck（有就查）
check-scripts:
    bash -n scripts/bootstrap.sh
    @if command -v shellcheck >/dev/null 2>&1; then shellcheck -e SC2086,SC2016 scripts/bootstrap.sh || true; fi

check: check-assets check-scripts
    @if [ -f daemon/go.mod ]; then (cd daemon && go vet ./... && go test ./...); fi
    @if [ -f desktop/package.json ]; then (cd desktop && npm test && npm run build); fi
    @echo "✅ ai-station-desktop check passed"
