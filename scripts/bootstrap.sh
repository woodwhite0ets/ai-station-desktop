#!/usr/bin/env bash
# ai-stationd 一键引导（新机器开箱）
#
#   sudo bash scripts/bootstrap.sh --token '一串随机token' --stack orca
#   bash scripts/bootstrap.sh --dry-run          # 只打印将要做的事
#
# 做的事：装二进制 → 生成配置 →（可选）套用参考清单 → 注册服务 → 探活 → 打印下一步。
# 幂等：已存在的配置和服务不会被覆盖；重复执行安全。
# 不含任何个人域名/IP：二进制来源、监听地址、令牌全部由参数或环境变量给出。
set -euo pipefail

ADDR="${AI_STATION_ADDR:-127.0.0.1:7777}"
TOKEN="${AI_STATION_TOKEN:-}"
USER_NAME="${AI_STATION_USER:-${SUDO_USER:-$(id -un)}}"
BIN_DST="${AI_STATION_BIN:-/usr/local/bin/ai-stationd}"
UNIT_PATH="/etc/systemd/system/ai-stationd.service"
BINARY_URL="${AI_STATION_BINARY_URL:-}"
STACK="${AI_STATION_STACK:-}"
STACKS_DIR="/etc/ai-station/stacks"
DRY_RUN=0
NO_SERVICE=0

say() { printf '%s\n' "$*"; }
step() { printf '\n\033[1m▸ %s\033[0m\n' "$*"; }
run() {
  if [ "$DRY_RUN" -eq 1 ]; then
    printf '  [dry-run] %s\n' "$*"
  else
    "$@"
  fi
}

while [ $# -gt 0 ]; do
  case "$1" in
    --addr) ADDR="$2"; shift 2 ;;
    --token) TOKEN="$2"; shift 2 ;;
    --user) USER_NAME="$2"; shift 2 ;;
    --stack) STACK="$2"; shift 2 ;;   # minimal | agent | orca | team | none
    --no-service) NO_SERVICE=1; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) sed -n '2,13p' "$0"; exit 0 ;;
    *) say "未知参数：$1"; exit 2 ;;
  esac
done

need_root() {
  [ "$(id -u)" -eq 0 ] && return 0
  say "需要 root 权限安装到 $BIN_DST —— 请用 sudo 重跑，或设置 AI_STATION_BIN 指向可写路径"
  exit 1
}

# 探活请求：优先 curl，其次 wget（最小发行版常见只有 busybox wget）
probe_health() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsS --max-time 2 "$1" 2>/dev/null
  elif command -v wget >/dev/null 2>&1; then
    wget -q -T 2 -O - "$1" 2>/dev/null
  else
    return 127
  fi
}

find_stack_profile() {
  local name="$1" script_dir candidate
  script_dir="$(cd "$(dirname "$0")" && pwd)"
  for candidate in "./config/stacks/stack-$name.json" "$script_dir/../config/stacks/stack-$name.json"; do
    [ -f "$candidate" ] && { printf '%s\n' "$candidate"; return 0; }
  done
  return 1
}

pick_binary() {
  local arch local_bin script_dir
  arch="$(uname -m)"
  case "$arch" in
    x86_64|amd64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) say "不支持的架构：$arch（目前发布 linux/{amd64,arm64}）" >&2; exit 1 ;;
  esac
  script_dir="$(cd "$(dirname "$0")" && pwd)"
  for local_bin in "./dist-bin/ai-stationd-linux-$arch" "$script_dir/../dist-bin/ai-stationd-linux-$arch"; do
    if [ -f "$local_bin" ]; then
      say "  使用本地二进制：$local_bin" >&2
      printf '%s\n' "$local_bin"
      return 0
    fi
  done
  if [ -n "$BINARY_URL" ]; then
    say "  从 $BINARY_URL 下载" >&2
    local tmp
    tmp="$(mktemp)"
    run curl -fsSL "$BINARY_URL" -o "$tmp"
    printf '%s\n' "$tmp"
    return 0
  fi
  say "  ✗ 找不到 ai-stationd 二进制：" >&2
  say "    1) 先在本机构建：just release-daemon（产物在 dist-bin/）" >&2
  say "    2) 或设置 AI_STATION_BINARY_URL 指向发布包地址后重跑" >&2
  exit 1
}

patch_config() {
  local path="$1" services="$2" addr="$3" token="$4"
  if command -v python3 >/dev/null 2>&1; then
    python3 - "$path" "$services" "$addr" "$token" <<'PY'
import json, sys
path, services, addr, token = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4]
with open(path) as f:
    cfg = json.load(f)
if addr:
    cfg["addr"] = addr
if token:
    cfg["token"] = token
if services and not cfg.get("servicesPath"):
    cfg["servicesPath"] = services
if services and cfg.get("servicesPath") and cfg["servicesPath"] != services:
    print("  已有 servicesPath，保留：" + cfg["servicesPath"])
with open(path, "w") as f:
    json.dump(cfg, f, indent=2, ensure_ascii=False)
    f.write("\n")
PY
  else
    # 没有 python3 的最小发行版：配置刚由 --init 生成、尚无手工改动，按同一 schema 重写
    cat > "$path" <<JSON
{
  "addr": "$addr",
  "token": "$token",
  "servicesPath": "$services",
  "linksPath": "",
  "wgInterface": "wg0",
  "wgPeerNames": {},
  "selftestBin": "",
  "selftestArgs": ["--json"],
  "selftestTimeout": "180s",
  "diskMounts": ["/"],
  "allowedOrigins": []
}
JSON
  fi
  chmod 600 "$path"
}

step "1/5 环境检查"
say "  用户       : $USER_NAME"
say "  监听地址   : $ADDR"
say "  令牌       : $([ -n "$TOKEN" ] && echo '已提供（写入配置，权限 0600）' || echo '未提供（仅本机回环可访问）')"
say "  二进制目标 : $BIN_DST"
say "  参考清单   : ${STACK:-未指定（自动发现本机服务）}"
say "  systemd    : $(command -v systemctl >/dev/null 2>&1 && echo '可用' || echo '不可用（将跳过服务注册）')"
[ "$DRY_RUN" -eq 1 ] || need_root

step "2/5 安装二进制"
SRC_BIN="$(pick_binary)"
run install -m 0755 "$SRC_BIN" "$BIN_DST"
case "$SRC_BIN" in
  /tmp/*) [ "$DRY_RUN" -eq 1 ] || rm -f "$SRC_BIN" ;;
esac

step "3/5 生成配置"
CONFIG_DIR="/home/$USER_NAME/.config/ai-station"
[ "$USER_NAME" = "root" ] && CONFIG_DIR="/root/.config/ai-station"
PROFILE_DST=""
if [ -n "$STACK" ] && [ "$STACK" != "none" ]; then
  if ! PROFILE_SRC="$(find_stack_profile "$STACK")"; then
    say "  ✗ 找不到参考清单 stack-$STACK.json（可用：minimal / agent / orca / team / none）"
    exit 1
  fi
  PROFILE_DST="$STACKS_DIR/stack-$STACK.json"
  run install -d -m 0755 "$STACKS_DIR"
  run install -m 0644 "$PROFILE_SRC" "$PROFILE_DST"
  say "  已放置参考清单：$PROFILE_DST"
fi

if [ -f "$CONFIG_DIR/config.json" ]; then
  say "  已存在配置，保留不覆盖：$CONFIG_DIR/config.json"
  if [ -n "$PROFILE_DST" ] && [ "$DRY_RUN" -eq 0 ]; then
    patch_config "$CONFIG_DIR/config.json" "$PROFILE_DST" "" ""
    say "  servicesPath → $PROFILE_DST（原本为空时）"
  fi
else
  run "$BIN_DST" --init >/dev/null
  if [ "$DRY_RUN" -eq 0 ] && [ -f "$CONFIG_DIR/config.json" ]; then
    patch_config "$CONFIG_DIR/config.json" "$PROFILE_DST" "$ADDR" "$TOKEN"
  fi
  say "  已生成：$CONFIG_DIR/config.json"
fi

step "4/5 注册系统服务"
if [ "$NO_SERVICE" -eq 1 ] || ! command -v systemctl >/dev/null 2>&1; then
  say "  跳过（--no-service 或本机无 systemd）。手动前台启动："
  say "    sudo $BIN_DST --config $CONFIG_DIR/config.json"
elif [ -f "$UNIT_PATH" ]; then
  say "  服务已存在，跳过：$UNIT_PATH"
else
  if [ "$DRY_RUN" -eq 1 ]; then
    printf '  [dry-run] 写入 %s 并 enable --now ai-stationd\n' "$UNIT_PATH"
  else
    cat > "$UNIT_PATH" <<UNIT
[Unit]
Description=AI Station daemon (workstation control plane)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=root
ExecStart=$BIN_DST --config $CONFIG_DIR/config.json
Restart=on-failure
RestartSec=3
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=read-only
PrivateTmp=true

[Install]
WantedBy=multi-user.target
UNIT
    say "  已写入：$UNIT_PATH"
  fi
  run systemctl daemon-reload
  run systemctl enable --now ai-stationd
fi

step "5/5 探活"
PROBE_HOST="${ADDR%:*}"
[ "$PROBE_HOST" = "0.0.0.0" ] && PROBE_HOST="127.0.0.1"
PROBE_PORT="${ADDR##*:}"
PROBED=0
if [ "$DRY_RUN" -eq 1 ]; then
  say "  [dry-run] 请求 http://$PROBE_HOST:$PROBE_PORT/api/health"
else
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    if probe_health "http://$PROBE_HOST:$PROBE_PORT/api/health" >/tmp/aistd-health.$$ 2>/dev/null; then
      say "  ✅ $(cat /tmp/aistd-health.$$)"
      rm -f /tmp/aistd-health.$$
      PROBED=1
      break
    fi
    sleep 1
  done
  if [ "$PROBED" -eq 0 ]; then
    if command -v curl >/dev/null 2>&1 || command -v wget >/dev/null 2>&1; then
      say "  ⚠️ 探活未通过：journalctl -u ai-stationd -n 50 --no-pager"
    else
      say "  ⚠️ 本机既没有 curl 也没有 wget，跳过探活；用浏览器打开 http://$PROBE_HOST:$PROBE_PORT/api/health 自行确认"
    fi
  fi
fi

step "完成"
LAN_IP="$(hostname -I 2>/dev/null | awk '{print $1}')"
cat <<NEXT

下一步（都在桌面端 AI Station 里点，不用再敲命令）：

  1. 工作站地址填：http://${LAN_IP:-<这台机器内网IP>}:${PROBE_PORT}
     · 该地址要求 daemon 绑 0.0.0.0（--addr 0.0.0.0:${PROBE_PORT}）并放行防火墙
     · 更推荐：反代成 https 域名后填域名（反代把 /api 转给 127.0.0.1:${PROBE_PORT}）
  2. 想让它更有用（可选，不填也能跑）：
     · servicesPath：${PROFILE_DST:-你的服务清单（未指定 --stack 时自动发现 systemd / docker）}
     · selftestBin ：外部自检命令（不填跑内置四项：磁盘 / 内存 / SSH / 容器）
     · 配置在：$CONFIG_DIR/config.json
  3. 可选进阶：WireGuard 单端口回连 / DNS-01 泛域名 HTTPS / restic 加密备份
     见 docs/COMPATIBILITY.md、docs/CONFIG.md、docs/SCENARIOS.md

NEXT
