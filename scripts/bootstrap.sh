#!/usr/bin/env bash
# ai-stationd 一键引导（新机器开箱）
#
#   sudo bash scripts/bootstrap.sh                        # 装好，只监听本机，令牌自动生成
#   sudo bash scripts/bootstrap.sh --addr 0.0.0.0:7777    # 让别的机器连上（令牌同样自动生成）
#   sudo bash scripts/bootstrap.sh --from-github owner/repo   # 公开 Release，不需要 token
#   bash scripts/bootstrap.sh --dry-run                   # 只打印将要做的事
#
# 做的事：装二进制 → 生成配置 →（可选）套用参考清单 → 注册服务 → 探活 → 打印下一步。
# 幂等：已存在的配置和服务不会被覆盖；重复执行安全。
# 令牌：省略 --token 时自动生成 32 字节随机串（hex）写进配置，只打印这一次。
# 不含任何个人域名/IP：二进制来源、监听地址、令牌全部由参数或环境变量给出。
# 脚本用了 bash 特性（pipefail/数组）；被 sh 调用时自动切回 bash，避免第 10 行就报错
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail

ADDR="${AI_STATION_ADDR:-127.0.0.1:7777}"
TOKEN="${AI_STATION_TOKEN:-}"
USER_NAME="${AI_STATION_USER:-${SUDO_USER:-$(id -un)}}"
BIN_DST="${AI_STATION_BIN:-/usr/local/bin/ai-stationd}"
UNIT_PATH="/etc/systemd/system/ai-stationd.service"
BINARY_URL="${AI_STATION_BINARY_URL:-}"
STACK="${AI_STATION_STACK:-}"
STACKS_DIR="/etc/ai-station/stacks"
FROM_GITHUB="${AI_STATION_FROM_GITHUB:-}"   # owner/repo：用 gh 从 Release 取二进制
GITHUB_TAG="${AI_STATION_GITHUB_TAG:-}"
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

usage() {
  cat <<'USAGE'
用法：sudo bash scripts/bootstrap.sh [选项]

  --token <串>        访问令牌；省略则自动生成 32 字节随机串（hex），写进配置并只打印一次
  --addr <host:port>  监听地址，默认 127.0.0.1:7777；要让别的机器连上才用 0.0.0.0:7777
  --from-github <owner/repo>
                      从该仓库的 GitHub Release 下载 ai-stationd（公开仓无需 token）
  --github-tag <tag>  配合 --from-github 指定版本，默认取 latest
  --stack <名>        参考清单：minimal | agent | orca | team | none
  --user <名>         配置目录归属用户，默认 SUDO_USER 或当前用户
  --no-service        不注册 systemd，只装二进制与配置
  --dry-run           只打印将要做的事，不改动系统
  -h, --help          显示这段帮助

环境变量：AI_STATION_BINARY_URL（直链下载）、AI_STATION_GITHUB_TOKEN（仅私有 fork 需要）、
          AI_STATION_ADDR / AI_STATION_TOKEN / AI_STATION_BIN / AI_STATION_STACK
文档：docs/BOOTSTRAP.md
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --addr) ADDR="$2"; shift 2 ;;
    --token) TOKEN="$2"; shift 2 ;;
    --user) USER_NAME="$2"; shift 2 ;;
    --stack) STACK="$2"; shift 2 ;;   # minimal | agent | orca | team | none
    --from-github) FROM_GITHUB="$2"; shift 2 ;;   # owner/repo（公开仓匿名可下，私有 fork 才要 token）
    --github-tag) GITHUB_TAG="$2"; shift 2 ;;
    --no-service) NO_SERVICE=1; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) say "未知参数：$1"; say "看帮助：bash $0 -h"; exit 2 ;;
  esac
done

# 省略 --token 时本地生成：32 字节随机 → 64 位 hex。只用 coreutils，不依赖 openssl。
gen_token() {
  od -An -tx1 -v -N32 /dev/urandom | tr -d ' \n'
}

# 监听地址是否只在本机（用于最后一步给出对得上的指引）
is_loopback_addr() {
  case "$1" in
    127.*|localhost*|"[::1]"*|::1*) return 0 ;;
    *) return 1 ;;
  esac
}

need_root() {
  [ "$(id -u)" -eq 0 ] && return 0
  # 目标目录（或它最近的已存在上级）可写时不需要 root
  local dir probe
  dir="$(dirname "$BIN_DST")"
  probe="$dir"
  while [ ! -d "$probe" ] && [ "$probe" != "/" ]; do probe="$(dirname "$probe")"; done
  if [ -w "$probe" ]; then
    say "  提示：$dir 当前用户可写，不需要 root（仅二进制安装这一步）"
    return 0
  fi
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

TOKEN_GH="${AI_STATION_GITHUB_TOKEN:-${GITHUB_TOKEN:-}}"

# 下载：curl 优先，其次 wget。公开 Release 匿名可下；
# 只有私有 fork 的资产需要 AI_STATION_GITHUB_TOKEN / GITHUB_TOKEN（放进 Authorization 头）。
download_binary() {
  local url="$1" out="$2"
  if command -v curl >/dev/null 2>&1; then
    if [ -n "$TOKEN_GH" ]; then
      curl -fsSL -H "Authorization: Bearer $TOKEN_GH" "$url" -o "$out"
    else
      curl -fsSL "$url" -o "$out"
    fi
    return $?
  fi
  if command -v wget >/dev/null 2>&1; then
    if [ -n "$TOKEN_GH" ]; then
      wget -q --header="Authorization: Bearer $TOKEN_GH" -O "$out" "$url"
    else
      wget -q -O "$out" "$url"
    fi
    return $?
  fi
  say "  ✗ 本机没有 curl 也没有 wget，装一个再跑：" >&2
  say "      Debian/Ubuntu: apt-get update && apt-get install -y curl" >&2
  say "      Fedora/Rocky : dnf install -y curl" >&2
  say "      Arch         : pacman -S --noconfirm curl" >&2
  say "      Alpine       : apk add curl" >&2
  return 1
}

# 校验：必须是 ELF 可执行文件（防止把 404 页面当成二进制装进去）
verify_binary() {
  local f="$1"
  if [ ! -s "$f" ]; then
    say "  ✗ 下载到的文件是空的" >&2
    return 1
  fi
  local magic
  magic="$(dd if="$f" bs=1 count=4 2>/dev/null | od -An -c | tr -d ' \n')"
  if [ "$magic" != "177ELF" ]; then
    say "  ✗ 下载到的不是 Linux 可执行文件（可能是 404 页面、或该 tag 下没有这个架构的资产）" >&2
    say "     公开仓：确认 --github-tag / 仓库名拼对了；私有 fork：需要 AI_STATION_GITHUB_TOKEN" >&2
    say "     或者把二进制拷到目标机（dist-bin/ 会被自动发现），或用 AI_STATION_BINARY_URL 直链" >&2
    return 1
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
  if [ -n "$FROM_GITHUB" ]; then
    # 公开仓的 Release 资产匿名可下，所以这里只拼一个普通 https 链接，不再依赖 gh CLI。
    if [ -n "$GITHUB_TAG" ]; then
      BINARY_URL="https://github.com/$FROM_GITHUB/releases/download/$GITHUB_TAG/ai-stationd-linux-$arch"
    else
      BINARY_URL="https://github.com/$FROM_GITHUB/releases/latest/download/ai-stationd-linux-$arch"
    fi
    say "  从 GitHub Release 取 ai-stationd-linux-$arch（$FROM_GITHUB${GITHUB_TAG:+ @$GITHUB_TAG}）" >&2
  fi
  if [ -n "$BINARY_URL" ]; then
    say "  从 $BINARY_URL 下载$([ -n "$TOKEN_GH" ] && echo '（带 token，私有 fork）')" >&2
    local tmp
    tmp="$(mktemp)"
    if [ "$DRY_RUN" -eq 1 ]; then
      # stderr：pick_binary 的 stdout 就是「二进制路径」，不能被预演信息污染
      printf '  [dry-run] download %s -> %s\n' "$BINARY_URL" "$tmp" >&2
    else
      download_binary "$BINARY_URL" "$tmp" || {
        # 没有下载工具时 download_binary 已给出安装指引，别再误导成「鉴权问题」
        if ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1; then
          exit 1
        fi
        say "  ✗ 下载失败：$BINARY_URL" >&2
        say "     公开仓库匿名可下，确认仓库名 / tag / 架构后重试" >&2
        say "     私有 fork 才需要：export AI_STATION_GITHUB_TOKEN=<有 repo 读权限的 token> 后重跑" >&2
        say "     或者把 ai-stationd 二进制拷到目标机（dist-bin/ 会被自动发现）" >&2
        exit 1
      }
      verify_binary "$tmp" || { say "  ✗ 二进制校验失败，中止安装" >&2; exit 1; }
    fi
    printf '%s\n' "$tmp"
    return 0
  fi
  say "  ✗ 找不到 ai-stationd 二进制：" >&2
  say "    1) 先在本机构建：just release-daemon（产物在 dist-bin/）" >&2
  say "    2) 或 --from-github <owner/repo> 从公开 Release 下载" >&2
  say "    3) 或设置 AI_STATION_BINARY_URL 指向发布包地址后重跑" >&2
  # --dry-run 只是预演，没二进制也要能把剩下的步骤走完给人看
  if [ "$DRY_RUN" -eq 1 ]; then
    say "  [dry-run] 没有可用二进制源，真跑时会在这一步中止" >&2
    printf '%s\n' "<需要 --from-github 或 AI_STATION_BINARY_URL 或 dist-bin/ 里的二进制>"
    return 0
  fi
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
say "  监听地址   : $ADDR$([ "$ADDR" = "127.0.0.1:7777" ] && echo '（默认：仅本机可访问）')"
say "  令牌       : $([ -n "$TOKEN" ] && echo '已提供（写入配置，权限 0600）' || echo '未提供 → 首次生成配置时自动生成 32 字节随机串，只打印一次')"
say "  二进制目标 : $BIN_DST"
say "  参考清单   : ${STACK:-未指定（自动发现本机服务）}"
say "  systemd    : $(command -v systemctl >/dev/null 2>&1 && echo '可用' || echo '不可用（将跳过服务注册）')"
[ "$DRY_RUN" -eq 1 ] || need_root

step "2/5 安装二进制"
SRC_BIN="$(pick_binary)"
if [ "$DRY_RUN" -eq 0 ] && { [ -z "$SRC_BIN" ] || [ ! -s "$SRC_BIN" ]; }; then
  say "  ✗ 没有拿到可用的二进制（源为空），中止安装" >&2
  exit 1
fi
run install -d -m 0755 "$(dirname "$BIN_DST")"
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

CONFIG_EXISTS=0
TOKEN_GENERATED=0
[ -f "$CONFIG_DIR/config.json" ] && CONFIG_EXISTS=1
# 不给令牌就自己造一个：公开仓的默认路径不该要求用户手搓随机串
if [ "$CONFIG_EXISTS" -eq 0 ] && [ -z "$TOKEN" ]; then
  TOKEN="$(gen_token)"
  TOKEN_GENERATED=1
fi

if [ "$CONFIG_EXISTS" -eq 1 ]; then
  say "  已存在配置，保留不覆盖：$CONFIG_DIR/config.json（令牌未改动）"
  if [ -n "$PROFILE_DST" ] && [ "$DRY_RUN" -eq 0 ]; then
    patch_config "$CONFIG_DIR/config.json" "$PROFILE_DST" "" ""
    say "  servicesPath → $PROFILE_DST（原本为空时）"
  fi
else
  run "$BIN_DST" --init >/dev/null
  if [ "$DRY_RUN" -eq 0 ] && [ -f "$CONFIG_DIR/config.json" ]; then
    patch_config "$CONFIG_DIR/config.json" "$PROFILE_DST" "$ADDR" "$TOKEN"
  fi
  if [ "$DRY_RUN" -eq 1 ]; then
    say "  [dry-run] 写入 addr=$ADDR（令牌$([ "$TOKEN_GENERATED" -eq 1 ] && echo '为本次随机生成，写入后只打印一次' || echo '按 --token 写入')）"
  else
    say "  已生成：$CONFIG_DIR/config.json（权限 0600）"
  fi
fi

# 只打印这一次：令牌不会存进任何日志或 unit 文件，错过只能重生
if [ "$TOKEN_GENERATED" -eq 1 ] && [ "$DRY_RUN" -eq 0 ]; then
  cat <<TOKENBOX

  ⚠️  访问令牌（只显示这一次，请立刻存好 —— 桌面端连接时要用）：

      $TOKEN

      已写入 $CONFIG_DIR/config.json（权限 0600）。
      丢了就把该文件里的 token 清空后重跑本脚本，或用桌面端向导里的重置。
TOKENBOX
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
# 取内网 IP：hostname -I 不是所有系统都支持（Arch 的 inetutils 就没有 -I），
# 失败时退回 ip route，再不行就留占位符。赋值本身绝不能把脚本带崩（set -e）。
LAN_IP=""
LAN_IP="$(hostname -I 2>/dev/null | awk '{print $1}')" || true
if [ -z "$LAN_IP" ]; then
  LAN_IP="$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="src"){print $(i+1); exit}}')" || true
fi
cat <<NEXT

下一步（都在桌面端 AI Station 里点，不用再敲命令）：

  1. 工作站地址填：
     · http://${LAN_IP:-<这台机器内网IP>}:${PROBE_PORT}
NEXT
if is_loopback_addr "$ADDR"; then
  cat <<NEXT
     · 当前监听 $ADDR：只有本机（或同机反代）能连，别的机器连不上
     · 要让局域网里的桌面端连上（进阶）：
         sudo bash $0 --addr 0.0.0.0:${PROBE_PORT}
       已装过就先在 $CONFIG_DIR/config.json 把 addr 改掉，再 systemctl restart ai-stationd
     · 更推荐：反代成 https 域名后填域名（反代把 /api 转给 127.0.0.1:${PROBE_PORT}）
NEXT
else
  cat <<NEXT
     · 已监听 $ADDR：只放行你自己的网段，不要把这个端口映射到公网
     · 更推荐：反代成 https 域名后填域名（反代把 /api 转给 127.0.0.1:${PROBE_PORT}）
NEXT
fi
cat <<NEXT
  2. 想让它更有用（可选，不填也能跑）：
     · servicesPath：${PROFILE_DST:-你的服务清单（未指定 --stack 时自动发现 systemd / docker）}
     · selftestBin ：外部自检命令（不填跑内置四项：磁盘 / 内存 / SSH / 容器）
     · 配置在：$CONFIG_DIR/config.json
  3. 可选进阶：WireGuard 单端口回连 / DNS-01 泛域名 HTTPS / restic 加密备份
     见 docs/COMPATIBILITY.md、docs/CONFIG.md、docs/SCENARIOS.md

NEXT
