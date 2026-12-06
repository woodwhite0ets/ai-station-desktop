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

环境变量：AI_STATION_BINARY_URL（直链下载，也接受 file:///本地/路径）、AI_STATION_GITHUB_TOKEN（仅私有 fork 需要）、
          AI_STATION_ADDR / AI_STATION_TOKEN / AI_STATION_BIN / AI_STATION_STACK、
          AI_STATION_DL_CONNECT_TIMEOUT / AI_STATION_DL_MAX_TIME（下载超时秒数，默认 10 / 300）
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

# 探活请求：优先 curl，其次 wget（最小发行版常见只有 busybox wget）。
# 一律绕过代理：探的目标永远是本机自己的端点（回环，或本机网卡地址），
# 代理连不到它。用户 export 了 http_proxy 之后，走代理的 curl 会连不上 127.0.0.1，
# 于是「有 daemon 在应答」被判成「端口被别的进程占用」——这条修复专门堵这个误判。
# 下载（download_once）不吃这条规则：那才是真需要代理出去的地方。
probe_health() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsS --noproxy '*' --max-time 2 "$1" 2>/dev/null
  elif command -v wget >/dev/null 2>&1; then
    # wget 的「别用代理」选项各版本不一（GNU 认 --no-proxy，busybox 认 -Y），
    # 直接把代理变量摘掉：两条分支上都是同一条规则，也不依赖 wget 的版本。
    env -u http_proxy -u https_proxy -u HTTP_PROXY -u HTTPS_PROXY \
        -u all_proxy -u ALL_PROXY -u ftp_proxy -u FTP_PROXY \
      wget -q -T 2 -O - "$1" 2>/dev/null
  else
    return 127
  fi
}

# 把 addr 拆成 host / port（IPv6 写 [::1]:7777 也能拆）
split_addr() {
  local addr="$1"
  ADDR_PORT="${addr##*:}"
  ADDR_HOST="${addr%:*}"
  ADDR_HOST="${ADDR_HOST#[}"
  ADDR_HOST="${ADDR_HOST%]}"
  if [ -z "$ADDR_HOST" ]; then ADDR_HOST="127.0.0.1"; fi
}

# 这些监听地址在本机做连接测试时一律折算成 127.0.0.1
connect_host() {
  case "$1" in
    0.0.0.0|""|"*"|"[::]"|::) printf '127.0.0.1\n' ;;
    *) printf '%s\n' "$1" ;;
  esac
}

# 端口上是否已经有人在 listen：/dev/tcp 是 bash 内建，不依赖 ss / nc / curl
port_connectable() {
  local host port
  host="$(connect_host "$1")"
  port="$2"
  (exec 3<>"/dev/tcp/$host/$port") >/dev/null 2>&1
}

# 只有真的 daemon 才返回 "ok":true；静态站、反代 404 页、别人的服务一律不算探活成功
health_ok() {
  local body
  body="$(probe_health "$1" 2>/dev/null)" || return 1
  case "$body" in
    *'"ok":true'*|*'"ok": true'*) return 0 ;;
  esac
  return 1
}

# 占用者线索：有 ss 就贴一行出来，没有就说清楚查不到
port_occupant_hint() {
  local port="$1" line=""
  if command -v ss >/dev/null 2>&1; then
    line="$(ss -ltnp "sport = :$port" 2>/dev/null | sed -n '2p')" || true
    if [ -z "$line" ]; then
      line="$(ss -ltnp 2>/dev/null | awk -v p=":$port" '$4 ~ p"$" {print; exit}')" || true
    fi
  elif command -v lsof >/dev/null 2>&1; then
    line="$(lsof -nP -iTCP:"$port" -sTCP:LISTEN 2>/dev/null | sed -n '2p')" || true
  fi
  if [ -n "$line" ]; then
    printf '%s\n' "$line"
  else
    printf '未查出（本机没有 ss 也没有 lsof，或该进程属于别的用户）\n'
  fi
}

# 前台跑一小段，把 daemon 自己的输出（stdout+stderr）抓回来。
# 没有 systemd 的机器上这是唯一能看到它日志的办法：journalctl 在那里根本跑不了。
# 结果放 FG_OUT；返回 0 = 它起来了并一直在跑（被 timeout 到点杀掉也给 124），非 0 = 它自己退出了。
FG_OUT=""
capture_foreground_run() {
  local secs="${1:-3}" rc=0 pid="" log
  FG_OUT=""
  if command -v timeout >/dev/null 2>&1; then
    FG_OUT="$(timeout "$secs" "$BIN_DST" --config "$CONFIG_DIR/config.json" 2>&1)" || rc=$?
  else
    log="/tmp/aistd-fg.$$"
    "$BIN_DST" --config "$CONFIG_DIR/config.json" >"$log" 2>&1 &
    pid=$!
    sleep 2
    if kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      rc=124
    else
      wait "$pid" 2>/dev/null || rc=$?
    fi
    wait "$pid" 2>/dev/null || true
    FG_OUT="$(cat "$log" 2>/dev/null)" || true
    rm -f "$log"
  fi
  [ "$rc" -eq 124 ] || [ "$rc" -eq 0 ]
}

# 探活失败时把 daemon 自己的话说出来：有 systemd 看 journalctl，
# 没有 systemd（journalctl 跑不了）就现抓一次前台输出
print_daemon_diagnostics() {
  if command -v journalctl >/dev/null 2>&1 && [ "$SYSTEMD_READY" -eq 1 ]; then
    say "  daemon 的实际输出（有 systemd 时）：" >&2
    systemctl --no-pager -l status ai-stationd 2>&1 | tail -n 8 | sed 's/^/    /' >&2 || true
    journalctl -u ai-stationd -n 30 --no-pager 2>&1 | sed 's/^/    /' >&2 || true
    say "    手动重试：sudo systemctl restart ai-stationd，再用 journalctl -u ai-stationd -n 50 --no-pager 看日志" >&2
    return 0
  fi
  say "  本机没有 systemd（journalctl 用不了），现抓一次 daemon 的前台输出：" >&2
  if capture_foreground_run 3; then
    if [ -n "$FG_OUT" ]; then printf '%s\n' "$FG_OUT" | sed 's/^/    /' >&2; fi
    say "    它自己能起来：问题不在二进制或配置，多半是服务没被拉起来——sudo systemctl status ai-stationd / sudo systemctl restart ai-stationd" >&2
  else
    if [ -n "$FG_OUT" ]; then printf '%s\n' "$FG_OUT" | sed 's/^/    /' >&2; fi
    say "    上面是它自己打印的错误：按提示修（端口 / 配置）后再重跑" >&2
  fi
  say "    手动前台启动就能看到它的完整输出：sudo $BIN_DST --config $CONFIG_DIR/config.json" >&2
}

TOKEN_GH="${AI_STATION_GITHUB_TOKEN:-${GITHUB_TOKEN:-}}"

# 下载超时：GitHub 资产在大陆「连不上也不报错」是常态，没有超时就等于永久挂住
# （实测在干净容器里静默挂了 27 分钟，人不 kill 它就不返回）。两个默认值之外的
# 变量名带 DL_ 前缀，调小只是为了自测，正常安装不用碰。
DL_CONNECT_TIMEOUT="${AI_STATION_DL_CONNECT_TIMEOUT:-10}"
DL_MAX_TIME="${AI_STATION_DL_MAX_TIME:-300}"
DL_WGET_TIMEOUT="${AI_STATION_DL_WGET_TIMEOUT:-30}"
DL_TRIES="${AI_STATION_DL_TRIES:-2}"
DL_RETRY_SLEEP="${AI_STATION_DL_RETRY_SLEEP:-2}"

# 单次下载：curl 优先，其次 wget。公开 Release 匿名可下；
# 只有私有 fork 的资产需要 AI_STATION_GITHUB_TOKEN / GITHUB_TOKEN（放进 Authorization 头）。
# 进度：stderr 是 tty 时给进度条（curl -#），不是 tty 就只留错误，由调用方打开始/结束两行。
download_once() {
  local url="$1" out="$2" progress=(-sS) auth=() header=()
  rm -f "$out"
  if command -v curl >/dev/null 2>&1; then
    if [ -t 2 ]; then progress=(-#); fi
    if [ -n "$TOKEN_GH" ]; then auth=(-H "Authorization: Bearer $TOKEN_GH"); fi
    # 外层 timeout 再套一层：--max-time 管单次请求，DNS 卡住之类的极端情况由它兜底
    if command -v timeout >/dev/null 2>&1; then
      timeout "$((DL_MAX_TIME + 15))" curl "${progress[@]}" "${auth[@]}" \
        --connect-timeout "$DL_CONNECT_TIMEOUT" --max-time "$DL_MAX_TIME" \
        -fL "$url" -o "$out"
    else
      curl "${progress[@]}" "${auth[@]}" \
        --connect-timeout "$DL_CONNECT_TIMEOUT" --max-time "$DL_MAX_TIME" \
        -fL "$url" -o "$out"
    fi
    return $?
  fi
  if command -v wget >/dev/null 2>&1; then
    # wget 默认自己重试 20 次：服务器「接了连接不回包」时会一直被它重试，等于不失败。
    # --tries=1 关掉它自己的重试（重试由 download_binary 统一做一次），总时长靠外层 timeout。
    if [ -n "$TOKEN_GH" ]; then header=(--header="Authorization: Bearer $TOKEN_GH"); fi
    if [ -t 2 ]; then
      if command -v timeout >/dev/null 2>&1; then
        timeout "$DL_MAX_TIME" wget --timeout="$DL_WGET_TIMEOUT" --tries=1 \
          "${header[@]}" -O "$out" "$url"
      else
        wget --timeout="$DL_WGET_TIMEOUT" --tries=1 "${header[@]}" -O "$out" "$url"
      fi
    elif command -v timeout >/dev/null 2>&1; then
      timeout "$DL_MAX_TIME" wget -q --timeout="$DL_WGET_TIMEOUT" --tries=1 \
        "${header[@]}" -O "$out" "$url"
    else
      wget -q --timeout="$DL_WGET_TIMEOUT" --tries=1 "${header[@]}" -O "$out" "$url"
    fi
    return $?
  fi
  say "  ✗ 本机没有 curl 也没有 wget，装一个再跑：" >&2
  say "      Debian/Ubuntu: apt-get update && apt-get install -y curl" >&2
  say "      Fedora/Rocky : dnf install -y curl" >&2
  say "      Arch         : pacman -S --noconfirm curl" >&2
  say "      Alpine       : apk add curl" >&2
  return 127
}

# 下载 = 打印开始行 + 至多 DL_TRIES 次尝试（间隔 DL_RETRY_SLEEP 秒）+ 打印结束行。
# 任何一个环节都别再是「静默挂住」：开始有行、失败有原因、重试有编号、成功有 ✓。
# 所有进度信息都走 stderr：pick_binary 的 stdout 只能是二进制路径，不能被聊天污染。
download_binary() {
  local url="$1" out="$2" attempt rc name
  name="${3:-${url##*/}}"
  if ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1; then
    # 缺下载工具不是网络问题，别重试：download_once 会打印四条安装命令，返回 127
    download_once "$url" "$out"
    return 127
  fi
  say "  正在下载 $name（约 6 MB）…" >&2
  for attempt in $(seq 1 "$DL_TRIES"); do
    rc=0
    download_once "$url" "$out" || rc=$?
    if [ "$rc" -eq 0 ] && [ -s "$out" ]; then
      say "  ✓ 下载完成：$name" >&2
      return 0
    fi
    say "  ✗ 第 $attempt 次下载失败（退出码 $rc）" >&2
    if [ "$attempt" -lt "$DL_TRIES" ]; then
      say "  ${DL_RETRY_SLEEP} 秒后重试（第 $((attempt + 1)) 次尝试）…" >&2
      sleep "$DL_RETRY_SLEEP"
    fi
  done
  rm -f "$out"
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
  local arch local_bin script_dir rc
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
      printf '  [dry-run] 超时：连接 %ss / 单次最长 %ss（curl）或读超时 %ss（wget）；失败重试 %s 次，间隔 %ss\n' \
        "$DL_CONNECT_TIMEOUT" "$DL_MAX_TIME" "$DL_WGET_TIMEOUT" "$DL_TRIES" "$DL_RETRY_SLEEP" >&2
    else
      download_binary "$BINARY_URL" "$tmp" || {
        rc=$?
        # 没有下载工具时 download_once 已给出安装指引，别再误导成「鉴权问题」
        if [ "$rc" -eq 127 ]; then exit 1; fi
        say "  ✗ 下载失败：$BINARY_URL" >&2
        say "     公开仓库匿名可下，确认仓库名 / tag / 架构后重试" >&2
        say "     网络到 GitHub 不通或很慢时，可以设代理：export https_proxy=http://<你的代理>:<端口> 后重跑" >&2
        say "     或者从任意地方把二进制拷过来：AI_STATION_BINARY_URL=file:///path/to/ai-stationd 重跑" >&2
        say "       （已经有本地文件时放进 dist-bin/ 会被自动发现，或用 AI_STATION_BIN 指定安装目标）" >&2
        say "     私有 fork 才需要：export AI_STATION_GITHUB_TOKEN=<有 repo 读权限的 token> 后重跑" >&2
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

# 配置目录（第 1 步的端口预检提示也要用，所以提前算好）
CONFIG_DIR="/home/$USER_NAME/.config/ai-station"
if [ "$USER_NAME" = "root" ]; then CONFIG_DIR="/root/.config/ai-station"; fi

# daemon 是否该由 systemd 拉起：第 4/5 步、探活判定与收尾文案都按它分支
SYSTEMD_READY=0
if [ "$NO_SERVICE" -eq 0 ] && command -v systemctl >/dev/null 2>&1; then SYSTEMD_READY=1; fi

# 已装过时 daemon 实际用的监听地址来自配置文件（脚本不覆盖已有配置），
# --addr 只在首次生成配置时生效 —— 两者不一致时按配置里的来，免得探错了端口。
CFG_ADDR=""
CONFIG_EXISTS=0
if [ -f "$CONFIG_DIR/config.json" ]; then
  CONFIG_EXISTS=1
  CFG_ADDR="$(sed -n 's/.*"addr"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$CONFIG_DIR/config.json" 2>/dev/null | head -1)" || true
fi
if [ -n "$CFG_ADDR" ] && [ "$CFG_ADDR" != "$ADDR" ]; then
  ADDR_KEPT="$ADDR"
  ADDR="$CFG_ADDR"
fi

step "1/5 环境检查"
say "  用户       : $USER_NAME"
say "  监听地址   : $ADDR$([ "$ADDR" = "127.0.0.1:7777" ] && echo '（默认：仅本机可访问）')"
say "  令牌       : $([ -n "$TOKEN" ] && echo '已提供（写入配置，权限 0600）' || echo '未提供 → 首次生成配置时自动生成 32 字节随机串，只打印一次')"
say "  二进制目标 : $BIN_DST"
say "  参考清单   : ${STACK:-未指定（自动发现本机服务）}"
say "  systemd    : $([ "$SYSTEMD_READY" -eq 1 ] && echo '可用' || echo '不可用（跳过服务注册；daemon 需要你手动启动，见第 4 步）')"
if [ -n "${ADDR_KEPT:-}" ]; then
  say "  注意       : 已存在配置，实际监听地址以配置为准：$ADDR（--addr $ADDR_KEPT 只在首次生成配置时生效）"
  say "               要改就编辑 $CONFIG_DIR/config.json 的 addr，或先删掉该文件再重跑"
fi
[ "$DRY_RUN" -eq 1 ] || need_root

# 端口预检：daemon 要自己 bind 这个地址。端口被别的进程占着时 bind 会失败，
# 而脚本以前到第 5 步只打个警告就打印「完成」+ exit 0 —— 用户以为装好了，
# 连上去却是别人的页面。这里在动手之前就判定：自己人（已有 ai-stationd）算幂等，别人就算失败。
split_addr "$ADDR"
PORT_BUSY=0
PORT_OURS=0
PORT_OCCUPANT=""
if port_connectable "$ADDR_HOST" "$ADDR_PORT"; then
  PORT_BUSY=1
  if health_ok "http://$(connect_host "$ADDR_HOST"):$ADDR_PORT/api/health"; then
    PORT_OURS=1
  fi
fi
if [ "$PORT_BUSY" -eq 0 ]; then
  say "  端口预检   : $ADDR 空闲"
elif [ "$PORT_OURS" -eq 1 ]; then
  say "  端口预检   : $ADDR 上已有 ai-stationd 在应答（幂等重跑，不会重复启动）"
elif ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1; then
  # 无法确认占用者是谁：既不误判别人的服务，也不把重跑当失败
  say "  端口预检   : ⚠ $ADDR 已在监听，但本机没有 curl/wget，无法确认是不是 ai-stationd 自己"
  say "               按已在运行处理；若实际是别的服务占用，请换端口：--addr 127.0.0.1:<另一个端口>"
else
  PORT_OCCUPANT="$(port_occupant_hint "$ADDR_PORT")"
  say "  端口预检   : ✗ $ADDR 已被别的进程占用" >&2
  say "    占用者     : $PORT_OCCUPANT" >&2
  say "    处理办法：" >&2
  say "      · 先停掉上面那个服务，再重跑本脚本（幂等，不会重复装）" >&2
  if [ "$CONFIG_EXISTS" -eq 1 ]; then
    say "      · 或换端口：改 $CONFIG_DIR/config.json 里的 addr 后重启 daemon（已有配置时 --addr 不生效）" >&2
  else
    say "      · 或换端口：加 --addr 127.0.0.1:<另一个端口> 重跑" >&2
  fi
  if [ "$DRY_RUN" -eq 1 ]; then
    say "    [dry-run] 真跑时会在这里中止（exit 1）" >&2
  else
    exit 1
  fi
fi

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

TOKEN_GENERATED=0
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
if [ "$SYSTEMD_READY" -eq 0 ]; then
  if [ "$NO_SERVICE" -eq 1 ]; then
    say "  跳过（--no-service）：daemon 不会自动启动，需要你手动前台运行："
  else
    say "  跳过（本机没有 systemd）：daemon 不会自动启动，需要你手动前台运行："
  fi
  say "    sudo $BIN_DST --config $CONFIG_DIR/config.json"
  say "  （前台运行，Ctrl-C 停止；开机自启需要你自己写 init / 守护脚本，见 docs/BOOTSTRAP.md）"
elif [ -f "$UNIT_PATH" ]; then
  say "  服务已存在：$UNIT_PATH"
  run systemctl daemon-reload
  if [ "$PORT_OURS" -eq 1 ]; then
    say "  $ADDR 上已有 ai-stationd 在应答，本次不再启动（幂等）"
    run systemctl enable ai-stationd
  else
    run systemctl enable --now ai-stationd
  fi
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
  if [ "$PORT_OURS" -eq 1 ]; then
    # 已有实例在跑（手工起的）：只装 unit 保证下次开机自启，不动正在跑的那个
    say "  $ADDR 上已有 ai-stationd 在应答，本次不再启动（幂等）"
    run systemctl enable ai-stationd
  else
    run systemctl enable --now ai-stationd
  fi
fi

step "5/5 探活"
PROBE_HOST="$(connect_host "$ADDR_HOST")"
PROBE_PORT="$ADDR_PORT"
HEALTH_URL="http://$PROBE_HOST:$PROBE_PORT/api/health"
PROBE_STATE="skipped"
if [ "$DRY_RUN" -eq 1 ]; then
  say "  [dry-run] 请求 $HEALTH_URL"
  PROBE_STATE="dry-run"
elif ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1; then
  say "  ⚠️ 本机既没有 curl 也没有 wget，跳过探活；用浏览器打开 $HEALTH_URL 自行确认"
  PROBE_STATE="skipped-no-tool"
else
  PROBE_BODY=""
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    PROBE_BODY="$(probe_health "$HEALTH_URL" 2>/dev/null)" || PROBE_BODY=""
    case "$PROBE_BODY" in
      *'"ok":true'*|*'"ok": true'*) PROBE_STATE="passed"; break ;;
    esac
    sleep 1
  done
  if [ "$PROBE_STATE" = "passed" ]; then
    say "  ✅ $PROBE_BODY"
  elif [ "$SYSTEMD_READY" -eq 0 ] && [ "$PORT_OURS" -eq 0 ]; then
    # 本机没有 systemd（或 --no-service），脚本本来就不负责启动 daemon：这不是失败，
    # 但也不能叫「完成」—— 把还差的那一条命令给全，并当场冒烟验一次二进制。
    PROBE_STATE="not-started"
    say "  跳过：daemon 本次没有被启动（$([ "$NO_SERVICE" -eq 1 ] && echo '--no-service' || echo '本机没有 systemd')）"
    say "  先启动再回来验证："
    say "    sudo $BIN_DST --config $CONFIG_DIR/config.json    # 前台运行，Ctrl-C 停止"
    say "    curl -s $HEALTH_URL                            # 应返回 {\"ok\":true,...}"
    say ""
    say "  顺便冒烟测试一下：前台跑 3 秒，看它能不能真的监听 $ADDR"
    if capture_foreground_run 3; then
      if [ -n "$FG_OUT" ]; then printf '%s\n' "$FG_OUT" | sed 's/^/    /'; fi
      say "  ✓ 冒烟测试通过：daemon 能正常启动监听 $ADDR（3 秒后已停止，正式运行用上面那条命令）"
    else
      if [ -n "$FG_OUT" ]; then printf '%s\n' "$FG_OUT" | sed 's/^/    /' >&2; fi
      say "  ✗ 冒烟测试失败：daemon 起不来（见上面它自己的输出）" >&2
      PROBE_STATE="failed"
    fi
  else
    # 应该由 systemd 拉起却没拿到 ok:true（包括「服务已注册但停着」的重跑）——
    # 这就是失败：把 daemon 自己的话说出来，然后非零退出
    PROBE_STATE="failed"
    say "  ✗ 探活失败：$HEALTH_URL 没有返回 {\"ok\":true}" >&2
    print_daemon_diagnostics
  fi
fi

if [ "$PROBE_STATE" = "failed" ]; then
  say "" >&2
  say "✗ 安装没有完成：daemon 未能提供服务（见上面的实际输出）。 检查完后再重跑本脚本，幂等可重入。" >&2
  exit 1
fi

case "$PROBE_STATE" in
  passed) step "完成" ;;
  dry-run) step "完成（dry-run，未改动系统）" ;;
  not-started) step "装好，但 daemon 还没在跑（最后一步需要你手动启动）" ;;
  skipped-no-tool) step "装好（本机没有 curl/wget，未能自动探活）" ;;
  *) step "装好" ;;
esac
# 取内网 IP：hostname -I 不是所有系统都支持（Arch 的 inetutils 就没有 -I），
# 失败时退回 ip route，再不行就留占位符。赋值本身绝不能把脚本带崩（set -e）。
LAN_IP=""
LAN_IP="$(hostname -I 2>/dev/null | awk '{print $1}')" || true
if [ -z "$LAN_IP" ]; then
  LAN_IP="$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="src"){print $(i+1); exit}}')" || true
fi
if [ "$PROBE_STATE" = "not-started" ]; then
  NEXT_TITLE="下一步：先启动 daemon（上面第 5 步那条命令），再在桌面端 AI Station 里点："
else
  NEXT_TITLE="下一步（都在桌面端 AI Station 里点，不用再敲命令）："
fi
cat <<NEXT

$NEXT_TITLE

  1. 工作站地址填：
     · http://${LAN_IP:-<这台机器内网IP>}:${PROBE_PORT}
NEXT
if is_loopback_addr "$ADDR"; then
  cat <<NEXT
     · 当前监听 $ADDR：只有本机（或同机反代）能连，别的机器连不上
     · 要让局域网里的桌面端连上（进阶）：
         sudo bash $0 --addr 0.0.0.0:${PROBE_PORT}
       已装过就先在 $CONFIG_DIR/config.json 把 addr 改掉，然后重启 daemon：
         · 有 systemd 时：sudo systemctl restart ai-stationd
         · 没有 systemd 时：Ctrl-C 停掉前台那个 ai-stationd，用同样的命令重新启动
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
