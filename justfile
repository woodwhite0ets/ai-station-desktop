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

# 仓库样例是唯一真源；内嵌副本必须一致，否则二进制里的模板会和文档分叉
check-assets:
    python3 scripts/check-examples.py

check: check-assets
    @if [ -f daemon/go.mod ]; then (cd daemon && go vet ./... && go test ./...); fi
    @if [ -f desktop/package.json ]; then (cd desktop && npm run build); fi
    @echo "✅ ai-station-desktop check passed"
