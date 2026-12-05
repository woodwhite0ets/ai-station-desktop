# Standard Agent Workflow Entrypoint — ai-station-desktop
set shell := ["bash", "-euo", "pipefail", "-c"]

default:
    @just --list

status:
    git status -sb

check:
    python3 -m json.tool config/links.example.json >/dev/null
    @if [ -f daemon/go.mod ]; then (cd daemon && go test ./...); fi
    @if [ -f desktop/package.json ]; then (cd desktop && npm run build); fi
    @echo "✅ ai-station-desktop check passed"
