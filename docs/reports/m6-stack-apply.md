# M6 报告：`stack apply` —— 真的把链路装起来

分支 `feat/stack-apply`（从 `main` 的 `37851e4` 起）。**不 merge、不部署、不打 tag。**
契约：`docs/STACK-CONTRACT.md` §2 / §4 / §6；落地后的实际形状已回填到该文件新的 §7。

## 一、做了什么

| 位置 | 内容 |
| --- | --- |
| `daemon/internal/execute`（新） | 执行内核：`Setpgid` + 杀整个进程组（TERM→宽限→KILL）、`context.WithoutCancel`（`Detached`）、总/单步预算、每步输出尾部 8 KiB、审计行格式。`actions` 与 `stack apply` **共用这一份**，没有复制 |
| `daemon/internal/actions` | 内核改为调用 `internal/execute`（`Runner` 变类型别名、`tailBuffer`/`clampTail`/`procgroup` 变薄壳、审计改 `execute.AppendAudit`）；行为与既有测试不变（只把测试里的 `tb.dropped` 改成 `tb.Dropped`） |
| `daemon/internal/apply`（新） | `stack apply` 的执行面：四段式（detect→install→service→verify）、五种 installer、unit 生成与 systemd、agent 接线、状态/日志、服务清单登记 |
| `daemon/main.go` | `stack apply` 子命令分发（`apply` 依赖 `stack`，故分发放在 main，两个包保持单向依赖） |
| `daemon/internal/stack` | 导出 `Detector.Expand` / `IsAbsOrHomePath`（装配与探测共用同一套路径规则）；usage 补上 `apply` |
| `recipes/orca.json` + 内嵌副本 | `verify` 的 http 判据换成 `tcp 6768` + `orca-ide --version`（见「三、发现的问题」第 1 条） |
| `docs/STACK-CONTRACT.md` | §3 补 `apply`、§6 标 M6 完成、新增 **§7**（CLI、状态/日志、unit 模板、契约没写清处的选择） |
| `docs/API-CONTRACT.md` §13 | 示例里 orca 的 verify 文案同步 |
| 单测 | `internal/execute`（预算/超时/尾部输出/审计行/进程组）与 `internal/apply`（json/toml/yaml/env 四种合并、unit 渲染、网关 key 权限、`--only` 闭包、dry-run 零副作用、清单合并） |

`go.mod` 仍是零依赖（`go 1.22`，无任何 require）。

## 二、契约没写清、必须自己定的地方（都进了 `docs/STACK-CONTRACT.md` §7.4 与代码注释）

1. **没有 systemd 的机器（容器）** → 明确降级：不写 unit，按 `exec`+`args` 后台拉起（`Setsid` 脱离终端，pid/日志落状态目录），
   输出里说「不随开机自启」。不降级的话契约要求的「干净容器里装到全绿」永远做不到。
2. **`toml-merge` / `yaml-merge`** → **文本级合并**：只改列 0 的顶层标量键，其余行（注释、缩进、表）逐字节保留；
   目标键是多行/集合/下面带嵌套块、同名键出现两次、或文件看不出是这种格式 → **停手并指出行号**，原文不动。
   理由：零依赖是硬线、标准库没有 TOML/YAML；自己写完整解析器写坏了是用户配置的数据事故，
   「文本级合并 + 无法证明安全就停手」比「解析后重写」更保守（注释都不丢）。
3. **`tar.zst` / `tar.xz`** → 加载能过、执行时明确拒绝（标准库没有 zstd/xz；调外部 `tar` 等于把「能不能装」押在目标机器上装了什么）。
4. 顺带定的小口径：verify 有 **90 秒等待窗口**（`enable --now` 返回时进程常常还没监听端口），窗口内必须全绿，判据一点没放宽；
   `@LAN_ADDRESS@` 取**默认路由那块网卡**的私有 IPv4（第一版取「排序第一个私有地址」，在这台机器上取到了隧道地址 10.66.66.1）。

## 三、发现的问题（需要你决定）

1. **`recipes/orca.json` 原来的 verify 永远不可能通过**：它装的是 `orca-server-linux-*-tar.gz`（server-only 版），
   而 `GET /` 在这个 tarball 上一律 **404**（`orcad/out` 里只有 `cli` 与 `mobile-web`，没有 web 客户端 bundle）——
   旧判据「http 200 且响应体含 `Orca Web`」只对**桌面版**安装成立。已改成 `tcp 6768` + `orca-ide --version`
   （内置配方才允许 command 判据），**为什么这么改**写进了配方 `notes`、`docs/STACK-CONTRACT.md` §7.4 与
   `docs/API-CONTRACT.md` §13 的示例——一个永远不成立的 verify 会把每次安装都判成失败，比没有 verify 更糟；
   端口证明它跑起来了，版本证明跑的是我们刚装的那个。
2. **这台开发机不能直接跑 `apply`**：`~/.config/systemd/user/orca-serve.service` 与 `magpie.service` 是你自己维护的
   （`/usr/bin/orca-ide`、带 `MAGPIE_WEB_KEY`），必然与配方渲染的不同，apply 会走「不覆盖 + 给差异」（第 5-c 条有 dry-run 的差异原文）——**这是要的行为，不是缺陷**：
   装配不该把你自己的 unit 悄悄换成配方版本。我**没有**在你的真实 HOME 上执行过写操作；真 systemd 的验证用的是临时探针 unit（验完已删并 daemon-reload）。
3. 知识库（`kind=paths`，零服务）**不进服务清单**：清单条目必须有 `unit`，硬塞只会多一条永远「端口无应答」的噪声。
   契约没写这一点，我选了「只登记有 service 块的组件」，输出里说「2 条」（orca + magpie）。
4. 容器没有公网出口（这台机器 ufw `FORWARD` 是 DROP，`172.17.0.0/16` 出不去）。为了**不动防火墙**，验收用**本地 TLS 镜像**
   顶替 GitHub Release：容器内 `/etc/hosts` 把 `github.com` 指到镜像容器，`SSL_CERT_FILE` 指向自签 CA，镜像里放的是
   **从 GitHub 真下载下来的原始资产与官方 `sha256sums`/`SHA256SUMS`**。账要分两笔记：

   **已真实验证（代码路径）**
   - `release-binary` 的整条执行链：HTTPS 请求 → 200 → 读 body → 取 sha256 清单 → 解析 → 比对 → `tar.gz` 解包 → 剥顶层目录 → 建 `~/.local/bin/orca-ide` 符号链接 → `orca-ide --version` 能跑出 1.4.292；magpie 的裸 ELF 落 0755 后 `magpie --version` 出 0.1.5848。
   - **sha256 是拿真实字节对真实官方清单比过的**（镜像里的 sum 文件是 GitHub 原件），不是跳过校验。
   - TLS 握手本身也真跑（自签 CA 经 `SSL_CERT_FILE` 信任），不是明文 HTTP。

   **未验证（真实 GitHub 端到端）**
   - GitHub 侧的 DNS/TLS 链、`/releases/latest/download/` 的 **302 跳转到 objects.githubusercontent.com**、CDN 限速与中途断线后的重试时序、企业代理/证书拦截——这些**没有**在容器里经过真实 GitHub。
   - 资产名与"上游确实有这几个文件"是在宿主机用 `gh api repos/stablyai/orca/releases/latest` / `repos/yetone/magpie/releases/latest` 核过的（`v1.4.292` / `v0.1.5847`、`orca-server-linux-x64.tar.gz`、`orca-server-sha256sums.txt`、`magpie-cli-linux-amd64`、`SHA256SUMS`），但容器内那几次下载打的是镜像。
   - 结论：**"下载器在三重跳转/慢链路下的行为"没有实测**；首次真机装配时值得盯一眼第一步下载（`--dry-run` 会先打印完整 URL）。

## 四、验收（9 条，原始输出）

环境：`ubuntu:24.04`，无 systemd、`/root` 干净，PATH=`/usr/local/bin:/usr/bin:/bin:/root/.local/bin`，
二进制为 `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w"`（linux/amd64）。
**注意范围**：容器里 `https://github.com/...` 由本地 TLS 镜像应答（原因见第三节第 4 条）——
下面「验收通过」指的是**我们的代码路径**（含 sha256 比对、解包、建链接、起服务、验收判据），
**不是**「真实 GitHub 端到端」；两者别混成一句。

### 1) `stack apply --stack orca --dry-run` —— 全部步骤都打印，且没有任何副作用

```
装配档位 orca：以 Orca 为工作台（默认档：三件）
一台常开 Linux 上只跑三件：Orca 工作台 + magpie 模型网关 + 一个 markdown 知识库目录，Windows 上开 AI Station 和 Orca 客户端。装配完还会把本机已装的 agent 接到网关上（M6）。不装向量库、不装 embedding 模型——知识库是文件，agent 直接读。
模式：演练（--dry-run）：不会改动任何东西
本机局域网地址：172.17.0.6（替换 unit 里的 @LAN_ADDRESS@）

[1/3] orca —— Orca 工作台（host）
  detect : 不在位（二进制 orca-ide 不在 PATH · 路径 /root/.local/bin/orca-ide 不存在 · 路径 /opt/Orca/resources/bin/orca-ide 不存在 · 路径 /usr/bin/orca-ide 不存在 · 跳过 unit 判据：orca-serve.service（本机没有 systemctl） · 端口 127.0.0.1:6768 无应答）
  · [orca/install] 取发行版二进制 stablyai/orca ← orca-server-linux-x64.tar.gz
      写   : /root/.local/bin/orca-ide
      写   : /root/.local/opt/orca（解包目录）
      | 下载 https://github.com/stablyai/orca/releases/latest/download/orca-server-linux-x64.tar.gz
      | 校验 sha256（https://github.com/stablyai/orca/releases/latest/download/orca-server-sha256sums.txt）
      | 解包到 /root/.local/opt/orca（若包内只有一个顶层目录，剥掉它）
  service: 本机没有可用的 systemd（user）：降级处理
  service: 将降级直接启动 /root/.local/bin/orca-ide serve --bind 0.0.0.0 --pairing-address 172.17.0.6 --port 6768（本机没有 systemd，不写 unit、不随开机自启）
  verify : 将按判据验收 tcp 127.0.0.1:6768 可连
  verify : 将按判据验收 命令 orca-ide --version 退出码 0

[2/3] magpie —— 模型网关（magpie）
  detect : 不在位（二进制 magpie 不在 PATH · 路径 /root/.local/bin/magpie 不存在 · 路径 /root/.local/libexec/magpie 不存在 · 跳过 unit 判据：magpie.service（本机没有 systemctl） · 端口 127.0.0.1:3430 无应答）
  · [magpie/install] 取发行版二进制 yetone/magpie ← magpie-cli-linux-amd64
      写   : /root/.local/bin/magpie
      | 下载 https://github.com/yetone/magpie/releases/latest/download/magpie-cli-linux-amd64
      | 校验 sha256（https://github.com/yetone/magpie/releases/latest/download/SHA256SUMS）
      | 落盘到 /root/.local/bin/magpie（可执行位 0755）
  service: 将降级直接启动 /root/.local/bin/magpie serve --web=0.0.0.0:3430（本机没有 systemd，不写 unit、不随开机自启）
  verify : 将按判据验收 tcp 127.0.0.1:3430 可连

[3/3] kb —— markdown 知识库（默认，零服务）
  detect : 不在位（目录 ~/ai-workstation/kb 不存在或不可读）
  · [kb/install] 建目录 ~/ai-workstation/kb
      写   : /root/ai-workstation/kb
      写   : /root/ai-workstation/kb/README.md
      | 建目录 ~/ai-workstation/kb
      | 从二进制内置模板 kb/README.md 写入 /root/ai-workstation/kb/README.md（已存在则不动）
  service: 配方没有 service 块（kind=paths 不需要常驻）
  verify : 将按判据验收 目录 ~/ai-workstation/kb 存在且可读

配置（把本机已装的 agent 接到网关）
  claude：在位（/usr/local/bin/claude）
  跳过未安装的：aider、codex、gemini、opencode、qwen（agent 由你自己的渠道装，装配只负责接线）
  网关：http://127.0.0.1:3425（key 取自 caller-keys.json 的第 2 条（k1/lan），值一律打码）
  claude → /root/.claude/settings.json（json-merge）
     env.ANTHROPIC_AUTH_TOKEN = ***
     env.ANTHROPIC_BASE_URL = http://127.0.0.1:3425
     权限：0644 → 0600（真跑时会收紧：这次要写的值里有网关 key）
     将备份到 /root/.claude/settings.json.bak-20261206T172801Z 再写入（新文件权限 0600）
     verify: 将跑 claude --version（期望退出码 0）

装配结果
演练完成：上面列出的每一步都没有执行，也没有验收（真跑时才验收）。
agent 接线：claude
这是演练：上面每一步都没有执行，状态与日志文件也没有创建。
```

### 1-b) dry-run 前后 `~/.local/state` 与 `~/.local/bin` 的差异（0 行 = 无副作用）

```
dry-run exit=0
snapshot diff 行数=0（0 = 无副作用）
```

### 2) `stack apply --stack orca --yes` —— 三步全过、verify 全绿、退出 0

```
装配档位 orca：以 Orca 为工作台（默认档：三件）
一台常开 Linux 上只跑三件：Orca 工作台 + magpie 模型网关 + 一个 markdown 知识库目录，Windows 上开 AI Station 和 Orca 客户端。装配完还会把本机已装的 agent 接到网关上（M6）。不装向量库、不装 embedding 模型——知识库是文件，agent 直接读。
模式：真装配
本机局域网地址：172.17.0.6（替换 unit 里的 @LAN_ADDRESS@）

[1/3] orca —— Orca 工作台（host）
  detect : 不在位（二进制 orca-ide 不在 PATH · 路径 /root/.local/bin/orca-ide 不存在 · 路径 /opt/Orca/resources/bin/orca-ide 不存在 · 路径 /usr/bin/orca-ide 不存在 · 跳过 unit 判据：orca-serve.service（本机没有 systemctl） · 端口 127.0.0.1:6768 无应答）
  ✓ 取发行版二进制 stablyai/orca ← orca-server-linux-x64.tar.gz
  service: 本机没有可用的 systemd（user）：降级处理
  service: ! 本机没有 systemd，已降级直接后台启动（pid 97，日志 /root/.local/state/ai-station/orca-serve.service.log）——不随开机自启
  verify : ✓ tcp 127.0.0.1:6768 可连
  verify : ✓ 命令 orca-ide --version 退出码 0

[2/3] magpie —— 模型网关（magpie）
  detect : 不在位（二进制 magpie 不在 PATH · 路径 /root/.local/bin/magpie 不存在 · 路径 /root/.local/libexec/magpie 不存在 · 跳过 unit 判据：magpie.service（本机没有 systemctl） · 端口 127.0.0.1:3430 无应答）
  ✓ 取发行版二进制 yetone/magpie ← magpie-cli-linux-amd64
  service: ! 本机没有 systemd，已降级直接后台启动（pid 242，日志 /root/.local/state/ai-station/magpie.service.log）——不随开机自启
  verify : ✓ tcp 127.0.0.1:3430 可连

[3/3] kb —— markdown 知识库（默认，零服务）
  detect : 不在位（目录 ~/ai-workstation/kb 不存在或不可读）
  ✓ 建目录 ~/ai-workstation/kb
  service: 配方没有 service 块（kind=paths 不需要常驻）
  verify : ✓ 目录 ~/ai-workstation/kb 可读（1 项）

配置（把本机已装的 agent 接到网关）
  claude：在位（/usr/local/bin/claude）
  跳过未安装的：aider、codex、gemini、opencode、qwen（agent 由你自己的渠道装，装配只负责接线）
  网关：http://127.0.0.1:3425（key 取自 caller-keys.json 的第 2 条（k1/lan），值一律打码）
  claude → /root/.claude/settings.json（json-merge）
     env.ANTHROPIC_AUTH_TOKEN = ***
     env.ANTHROPIC_BASE_URL = http://127.0.0.1:3425
     权限：0644 → 0600（这次要写的值里有网关 key）
     已备份：/root/.claude/settings.json.bak-20261206T172815Z（0600）
     已写入（0600）
     verify: ✓ claude --version 退出码 0
服务清单已更新：/root/.config/ai-station/services.json（2 条，其中本次登记 2 条；其它条目原样保留）

装配结果
✓ 档位 orca 的组件都通过验收。
! 降级：orca-serve.service、magpie.service 没有 systemd 可用，已改为直接后台启动（不随开机自启）。
agent 接线：claude
审计日志：/root/.local/state/ai-station/apply-20261206T172802Z.log（只有时间/步骤/argv/退出码/耗时，不含输出）
状态文件：/root/.local/state/ai-station/apply.state.json（重跑从断点继续）

real	0m12.413s
user	0m5.103s
sys	0m0.925s
exit=0
```

### 3) `stack status` + 4) PATH 里直接跑 + 6) 幂等重跑 + 9) 日志里 key 明文次数

```
### 3) stack status --stack orca
档位 orca 现状（3/3 在位）
 ✓ orca           Orca 工作台（host）  · 二进制 /root/.local/bin/orca-ide · 跳过 unit 判据：orca-serve.service（本机没有 systemctl） · 端口 127.0.0.1:6768 有应答（1.4.292）
 ✓ magpie         模型网关（magpie）  · 二进制 /root/.local/bin/magpie · 跳过 unit 判据：magpie.service（本机没有 systemctl） · 端口 127.0.0.1:3430 有应答
 ✓ kb             markdown 知识库（默认，零服务）  · 目录 ~/ai-workstation/kb 里有 1 个.md文件

这个档位的组件都已在位。
exit=0

### 4) PATH 里直接跑
/root/.local/bin/orca-ide
/root/.local/bin/magpie
1.4.292
magpie 0.1.5848

### 6) 再跑一次 --yes（幂等）
装配档位 orca：以 Orca 为工作台（默认档：三件）
一台常开 Linux 上只跑三件：Orca 工作台 + magpie 模型网关 + 一个 markdown 知识库目录，Windows 上开 AI Station 和 Orca 客户端。装配完还会把本机已装的 agent 接到网关上（M6）。不装向量库、不装 embedding 模型——知识库是文件，agent 直接读。
模式：真装配
本机局域网地址：172.17.0.6（替换 unit 里的 @LAN_ADDRESS@）
断点续跑：上次这个状态文件里已完成的组件是 orca、magpie、kb（本次仍逐项 detect 复核）

[1/3] orca —— Orca 工作台（host）
  detect : 已在位（二进制 /root/.local/bin/orca-ide · 跳过 unit 判据：orca-serve.service（本机没有 systemctl） · 端口 127.0.0.1:6768 有应答）
  install: 跳过（已在位，不重复下载/解包）
  service: 本机没有可用的 systemd（user）：降级处理
  service: orca-serve 已在运行（pid 97，上次降级启动）
  verify : ✓ tcp 127.0.0.1:6768 可连
  verify : ✓ 命令 orca-ide --version 退出码 0

[2/3] magpie —— 模型网关（magpie）
  detect : 已在位（二进制 /root/.local/bin/magpie · 跳过 unit 判据：magpie.service（本机没有 systemctl） · 端口 127.0.0.1:3430 有应答）
  install: 跳过（已在位，不重复下载/解包）
  service: magpie 已在运行（pid 242，上次降级启动）
  verify : ✓ tcp 127.0.0.1:3430 可连

[3/3] kb —— markdown 知识库（默认，零服务）
  detect : 已在位（目录 ~/ai-workstation/kb 里有 1 个.md文件）
  install: 跳过（已在位，不重复下载/解包）
  service: 配方没有 service 块（kind=paths 不需要常驻）
  verify : ✓ 目录 ~/ai-workstation/kb 可读（1 项）

配置（把本机已装的 agent 接到网关）
  claude：在位（/usr/local/bin/claude）
  跳过未安装的：aider、codex、gemini、opencode、qwen（agent 由你自己的渠道装，装配只负责接线）
  网关：http://127.0.0.1:3425（key 取自 caller-keys.json 的第 2 条（k1/lan），值一律打码）
  claude → /root/.claude/settings.json（json-merge）
     env.ANTHROPIC_AUTH_TOKEN = ***
     env.ANTHROPIC_BASE_URL = http://127.0.0.1:3425
     已是目标值：不写、不备份（幂等）
     verify: ✓ claude --version 退出码 0
服务清单已更新：/root/.config/ai-station/services.json（2 条，其中本次登记 2 条；其它条目原样保留）

装配结果
✓ 档位 orca 的组件都通过验收。
agent 接线：claude
审计日志：/root/.local/state/ai-station/apply-20261206T172818Z.log（只有时间/步骤/argv/退出码/耗时，不含输出）
状态文件：/root/.local/state/ai-station/apply.state.json（重跑从断点继续）
exit=0
--- 配置是否被重写
(md5 相同)
--- 安装目录是否被重解包
(目录内容相同)

### 服务清单（§6 观测层接线）
{
  "services": [
    {
      "id": "orca",
      "kind": "user",
      "unit": "orca-serve.service",
      "ports": [
        6768
      ],
      "desc": "Orca 工作台（host）",
      "probe": {
        "type": "tcp",
        "hostPort": "127.0.0.1:6768"
      }
    },
    {
      "id": "magpie",
      "kind": "user",
      "unit": "magpie.service",
      "ports": [
        3430
      ],
      "desc": "模型网关（magpie）",
      "probe": {
        "type": "tcp",
        "hostPort": "127.0.0.1:3430"
      }
    }
  ]
}

### 9) 所有日志里 key 明文次数
/root/.local/state/ai-station/apply-20261206T172802Z.log:0
/root/.local/state/ai-station/apply-20261206T172818Z.log:0
```

### 5) 真 systemd：既有 unit active + 用 apply 渲染出的 unit 原文跑通 `enable --now`（临时探针，验完已删）

```
### 5a) 开发机上既有 unit
$ systemctl --user is-active orca-serve magpie
active
active

### 5b) 用 apply 渲染出的 unit 原文在真 systemd 上验证（一次性探针，验完即删）
$ systemctl --user daemon-reload && systemctl --user enable --now m6probe.service
Created symlink '/home/woodwhite/.config/systemd/user/default.target.wants/m6probe.service' → '/home/woodwhite/.config/systemd/user/m6probe.service'.
$ systemctl --user is-active m6probe.service
active
$ connect 127.0.0.1:18099
CONNECT_OK
$ systemctl --user disable --now m6probe.service && rm -f unit && daemon-reload
Removed '/home/woodwhite/.config/systemd/user/default.target.wants/m6probe.service'.
$ systemctl --user is-active m6probe.service（清理后）
inactive
```

### 5-c) 有 systemd 的机器上 dry-run 打印的 unit 全文（容器没有 systemd，走降级分支，unit 文本在这里取证）

```
装配档位 m6sys：M6 真 systemd 验收档
只有一个探针组件
模式：演练（--dry-run）：不会改动任何东西
追加配方目录：/tmp/m6sys
本机局域网地址：192.168.1.106（替换 unit 里的 @LAN_ADDRESS@）

[1/1] m6probe —— M6 验收探针（只用一个 http.server 证明 unit 模板 + enable --now 在真 systemd 上能跑）
  detect : 不在位（unit m6probe.service inactive）
  · [m6probe/install] 建目录 ~/.local/share/m6probe
      写   : /tmp/m6sb2/.local/share/m6probe
      | 建目录 ~/.local/share/m6probe
  · [m6probe/service] 写 unit m6probe.service（/tmp/m6sb2/.config/systemd/user/m6probe.service）
      写   : /tmp/m6sb2/.config/systemd/user/m6probe.service
      | # 由 ai-stationd stack apply 按配方 recipes/m6probe.json 的 service 块生成。
      | # 手改这个文件会在下次装配时被判成「与配方不一致」：要改就改配方。
      | [Unit]
      | Description=M6 验收探针（只用一个 http.server 证明 unit 模板 + enable --now 在真 systemd 上能跑）
      | After=network-online.target
      | Wants=network-online.target
      | 
      | [Service]
      | Type=simple
      | ExecStart=/usr/bin/python3 -m http.server 18099 --bind 127.0.0.1
      | Environment="PATH=/home/woodwhite/.local/bin:/home/woodwhite/.local/share/mise/shims:/home/woodwhite/.pi/agent/bin:/usr/local/sbin:/usr/local/bin:/usr/bin"
      | Restart=on-failure
      | RestartSec=5s
      | 
      | [Install]
      | WantedBy=default.target
  · [m6probe/service] daemon-reload（user）
      argv : systemctl --user daemon-reload
  · [m6probe/service] enable --now m6probe.service
      argv : systemctl --user enable --now m6probe.service
  verify : 将按判据验收 tcp 127.0.0.1:18099 可连

配置（把本机已装的 agent 接到网关）
  claude：在位（/home/woodwhite/.local/share/mise/shims/claude）
  codex：在位（/home/woodwhite/.local/bin/codex）
  gemini：在位（/home/woodwhite/.local/share/mise/shims/gemini）
  opencode：在位（/home/woodwhite/.local/bin/opencode）
  qwen：在位（/home/woodwhite/.local/share/mise/shims/qwen）
  跳过未安装的：aider（agent 由你自己的渠道装，装配只负责接线）
  ! 服务装配完成，agent 未接线：magpie 的 caller key 读不到（/tmp/m6sb2/.config/magpie/caller-keys.json）：stat /tmp/m6sb2/.config/magpie/caller-keys.json: no such file or directory

装配结果
演练完成：上面列出的每一步都没有执行，也没有验收（真跑时才验收）。
! agent 未接线：服务装配完成，agent 未接线：magpie 的 caller key 读不到（/tmp/m6sb2/.config/magpie/caller-keys.json）：stat /tmp/m6sb2/.config/magpie/caller-keys.json: no such file or directory
这是演练：上面每一步都没有执行，状态与日志文件也没有创建。
```

### 7) 失败即停：把 magpie 的 verify 端口改错 → 退出 1，状态文件只记已完成组件

```
装配档位 probe：失败即停演练（kb 先过、magpie 的 verify 被改错）
只用于验收
模式：真装配
追加配方目录：/recipes
本机局域网地址：172.17.0.8（替换 unit 里的 @LAN_ADDRESS@）

[1/2] kb —— markdown 知识库（默认，零服务）
  detect : 不在位（目录 ~/ai-workstation/kb 不存在或不可读）
  ✓ 建目录 ~/ai-workstation/kb
  service: 配方没有 service 块（kind=paths 不需要常驻）
  verify : ✓ 目录 ~/ai-workstation/kb 可读（1 项）

[2/2] magpie —— 模型网关（magpie）
  detect : 不在位（二进制 magpie 不在 PATH · 路径 /root/.local/bin/magpie 不存在 · 路径 /root/.local/libexec/magpie 不存在 · 跳过 unit 判据：magpie.service（本机没有 systemctl） · 端口 127.0.0.1:3430 无应答）
  ✓ 取发行版二进制 yetone/magpie ← magpie-cli-linux-amd64
  service: 本机没有可用的 systemd（user）：降级处理
  service: ! 本机没有 systemd，已降级直接后台启动（pid 30，日志 /root/.local/state/ai-station/magpie.service.log）——不随开机自启
  ✗ 验收没过（等了 1m30s）：tcp 127.0.0.1:3431 连不上：dial tcp 127.0.0.1:3431: connect: connection refused

装配结果
✗ 失败：magpie：验收没过（等了 1m30s）：tcp 127.0.0.1:3431 连不上：dial tcp 127.0.0.1:3431: connect: connection refused
  失败即停：依赖它的组件这次没有继续（契约 §4.6）。修好之后直接重跑，已完成的会显示「已在位」。
! 降级：magpie.service 没有 systemd 可用，已改为直接后台启动（不随开机自启）。
审计日志：/root/.local/state/ai-station/apply-20261206T172828Z.log（只有时间/步骤/argv/退出码/耗时，不含输出）
状态文件：/root/.local/state/ai-station/apply.state.json（重跑从断点继续）
exit=1

=== 状态文件（应当只有 kb）===
{
  "schemaVersion": 1,
  "stack": "probe",
  "startedAt": "2026-12-06T17:28:28Z",
  "updatedAt": "2026-12-06T17:29:59Z",
  "components": [
    {
      "id": "kb",
      "status": "已安装",
      "at": "2026-12-06T17:28:28Z"
    }
  ],
  "agents": [],
  "degraded": [
    "magpie.service"
  ]
}

=== 审计日志 ===
2026-12-06T17:28:28Z	apply	probe	--	-	-
2026-12-06T17:28:28Z	kb/install · 建目录 ~/ai-workstation/kb	[]	0	4ms
2026-12-06T17:28:29Z	magpie/install · 取发行版二进制 yetone/magpie ← magpie-cli-linux-amd64	[]	0	1.137s
2026-12-06T17:28:29Z	magpie/service · 降级启动 magpie.service	/root/.local/bin/magpie	0	0s
```

### 8) agents diff 证明：只多出 set 点名的两个键

```
--- /tmp/settings.before.json	2026-12-06 17:28:22.880463688 +0000
+++ /root/.claude/settings.json	2026-12-06 17:28:25.087992656 +0000
@@ -1,6 +1,14 @@
 {
-  "theme": "dark",
-  "env": { "SOME_OTHER_KEY": "keep-me" },
-  "permissions": { "allow": ["Bash(ls:*)"] },
-  "model": "opus"
+  "env": {
+    "ANTHROPIC_AUTH_TOKEN": "sk-lan-TESTKEY-42",
+    "ANTHROPIC_BASE_URL": "http://127.0.0.1:3425",
+    "SOME_OTHER_KEY": "keep-me"
+  },
+  "model": "opus",
+  "permissions": {
+    "allow": [
+      "Bash(ls:*)"
+    ]
+  },
+  "theme": "dark"
 }
diff 退出码=1

=== apply 后的完整文件 ===
{
  "env": {
    "ANTHROPIC_AUTH_TOKEN": "sk-lan-TESTKEY-42",
    "ANTHROPIC_BASE_URL": "http://127.0.0.1:3425",
    "SOME_OTHER_KEY": "keep-me"
  },
  "model": "opus",
  "permissions": {
    "allow": [
      "Bash(ls:*)"
    ]
  },
  "theme": "dark"
}

=== 权限/备份 ===
total 8
-rw------- 1 root root 253 Dec  6 17:28 settings.json
-rw------- 1 root root 129 Dec  6 17:28 settings.json.bak-20261206T172825Z

=== 备份内容（= apply 前的原文）===
{
  "theme": "dark",
  "env": { "SOME_OTHER_KEY": "keep-me" },
  "permissions": { "allow": ["Bash(ls:*)"] },
  "model": "opus"
}
```

### 8-b) 那次 `--only magpie` 的完整输出（顺带验证「刚装好的网关能在同一次装配里被 agent 接线用上」）

```
装配档位 orca：以 Orca 为工作台（默认档：三件）
一台常开 Linux 上只跑三件：Orca 工作台 + magpie 模型网关 + 一个 markdown 知识库目录，Windows 上开 AI Station 和 Orca 客户端。装配完还会把本机已装的 agent 接到网关上（M6）。不装向量库、不装 embedding 模型——知识库是文件，agent 直接读。
模式：真装配
本机局域网地址：172.17.0.7（替换 unit 里的 @LAN_ADDRESS@）

[1/3] orca —— 跳过（没在 --only 里）

[2/3] magpie —— 模型网关（magpie）
  detect : 不在位（二进制 magpie 不在 PATH · 路径 /root/.local/bin/magpie 不存在 · 路径 /root/.local/libexec/magpie 不存在 · 跳过 unit 判据：magpie.service（本机没有 systemctl） · 端口 127.0.0.1:3430 无应答）
  ✓ 取发行版二进制 yetone/magpie ← magpie-cli-linux-amd64
  service: 本机没有可用的 systemd（user）：降级处理
  service: ! 本机没有 systemd，已降级直接后台启动（pid 35，日志 /root/.local/state/ai-station/magpie.service.log）——不随开机自启
  verify : ✓ tcp 127.0.0.1:3430 可连

[3/3] kb —— 跳过（没在 --only 里）

配置（把本机已装的 agent 接到网关）
  claude：在位（/usr/local/bin/claude）
  跳过未安装的：aider、codex、gemini、opencode、qwen（agent 由你自己的渠道装，装配只负责接线）
  网关：http://127.0.0.1:3425（key 取自 caller-keys.json 的第 1 条（k1/lan），值一律打码）
  claude → /root/.claude/settings.json（json-merge）
     env.ANTHROPIC_AUTH_TOKEN = ***
     env.ANTHROPIC_BASE_URL = http://127.0.0.1:3425
     权限：0644 → 0600（这次要写的值里有网关 key）
     已备份：/root/.claude/settings.json.bak-20261206T172825Z（0600）
     已写入（0600）
     verify: ✓ claude --version 退出码 0
服务清单已更新：/root/.config/ai-station/services.json（1 条，其中本次登记 1 条；其它条目原样保留）

装配结果
✓ 档位 orca 的组件都通过验收。
! 降级：magpie.service 没有 systemd 可用，已改为直接后台启动（不随开机自启）。
agent 接线：claude
审计日志：/root/.local/state/ai-station/apply-20261206T172822Z.log（只有时间/步骤/argv/退出码/耗时，不含输出）
状态文件：/root/.local/state/ai-station/apply.state.json（重跑从断点继续）
apply exit=0
```

### 9) 汇总

| 项 | 结果 |
| --- | --- |
| `--dry-run` 输出里 magpie key 明文次数 | `0` |
| `--dry-run` 前后状态目录与 `~/.local/bin` 差异 | `0` 行 |
| 所有审计日志里 key 明文次数 | `0`（两个日志文件都是 0） |
| `settings.json` 里除点名的两个键外 | 其它键与值不变；原文留在 `settings.json.bak-<UTC>`（0600） |

## 五、第一轮复审对照（针对四条意见的回应）

| 你的意见 | 落在哪里 |
| --- | --- |
| ① orca 的 verify 改对了，配方 notes 与 §7.4 的说明要保留 | `recipes/orca.json` 的 `notes`（含「M6 实测（2026-12，干净 ubuntu:24.04）…」那段）、`docs/STACK-CONTRACT.md` §7.4 最后一行、`docs/API-CONTRACT.md` §13 示例，三处都在，且内嵌副本与仓库真源一致（`check-examples.py` 会拦住分叉） |
| ② 报告要分开写「代码路径已验证」与「真实 GitHub 端到端未验证」 | 本报告第三节第 4 条（分两小节列清），第四节表头也补了范围声明，第五节再列一次「没被真实验证」 |
| ③ 真 HOME 零写操作、临时探针 unit 验完即删；`apply` 走「不覆盖 + 给差异」是要的行为 | 第三节第 2 条（明确写成「要的行为，不是缺陷」）；`docs/STACK-CONTRACT.md` §7.3 也把这条固化成契约措辞 |
| ④ 契约措辞要与实现逐字一致；toml/yaml 必须回答「注释会不会丢、缩进会不会变、有没有测试」 | 新增 `docs/STACK-CONTRACT.md` **§7.5**：逐条列出行为 + 对应测试（注释不丢、未点名行逐字节不变、插入位置、幂等、点号路径/多行值/同名键/看不出格式各自停手）；代码侧同步收紧了三条：点号路径改为**在解析文件之前**就停手、新键插入位置与结尾换行固定、空行不重复补 |

## 六、没做 / 留给下一步（第一轮）

- **`desktop/` 一行没动**（装配页接线是下一步）。
- 「重跑从断点继续」只做到「detect 复核 + 状态文件记录」这一层：断点由 detect 决定，状态文件只用来提示上次跑到哪、
  以及证明「只有验收通过的才记」。**没有**实现「重跑时跳过已完成组件的 verify」——verify 是验收，重跑就该重新验收。
- `install: manual` 的组件不执行（只计数 + 结束时提醒）；内置配方里没有走这条路径的，所以它是「有代码没数据」的状态。
- 真机 `apply` 的完整流程没在你的 HOME 上跑过（见「三、发现的问题」第 2 条）：真 systemd 的 unit 生成/`enable --now`
  是拿渲染出来的 unit 原文单独验证的，`systemctl --user is-active orca-serve magpie` 是既有服务本来就 active。
- **真实 GitHub 端到端没有验证**（见第三节第 4 条）：容器里下载打的是本地 TLS 镜像；302 跳转、CDN 限速、
  中途断线的重试时序、代理/证书拦截这几段留给首次真机装配。
- `toml-merge` / `yaml-merge` 的边界（注释不丢/缩进不动/写不了的形状停手）现在逐条写在
  `docs/STACK-CONTRACT.md` §7.5，每一条都有对应用例；内置配方里只有 codex（TOML）与 aider（YAML）走这条路。


## 七、复审返修（2026-12 第二轮，5 条必改）

复审报告：`/data/bench/reviews/pr-20-apply-review.md`（我自己跑的 `go vet` / `go test` / `-race` / 三平台 build /
`check-examples.py` 也全绿）。下面逐条对应。

### 必改 1：agents 接线失败被吞（假成功）—— 已修

- `run()` 不再丢弃 `agentsPhase` 的返回值：**agent 段任何失败都并进 `failed`**，退出码 1。
  契约 §2.6 规则 7 只把「网关不存在 / 读不到 key / 没有可用条目」列为「只跳过、不判失败」，写不进去不在其中。
- 汇总分两段：组件那段说「✓ 组件 N/M 通过验收」，agent 那段单列「✗ 失败（agent 接线）」+「agent 接线：X 通过、Y 失败（名字）」，
  不再用「组件全绿」代表整条链路绿；`Result.AgentsFailed` 也带出来（将来的桌面端能显示）。
- 测试：`TestAgentsFailureFailsWholeRun`（断言 `res.Failed != ""`、`res.AgentsFailed = [claude]`、
  汇总里有「✗ 失败（agent 接线）」与「agent 接线：0 通过、1 失败」、输出无 key）。

真机最小复现（sandbox HOME，`~/.claude/settings.json` 是坏 JSON）：

```
$ HOME=/tmp/rev1 PATH=/tmp/rev1/bin:/usr/bin:/bin ai-stationd stack apply --stack orca --only kb --yes
配置（把本机已装的 agent 接到网关）
  claude：在位（/tmp/rev1/bin/claude）
  codex：在位（/usr/local/bin/codex）
  gemini：在位（/usr/local/bin/gemini）
  opencode：在位（/usr/local/bin/opencode）
  跳过未安装的：aider、qwen（agent 由你自己的渠道装，装配只负责接线）
  网关：http://127.0.0.1:3425（key 取自 caller-keys.json 的第 1 条（k1/lan），值一律打码）
  claude → /tmp/rev1/.claude/settings.json（json-merge）
     env.ANTHROPIC_AUTH_TOKEN = ***
     env.ANTHROPIC_BASE_URL = http://127.0.0.1:3425
  ✗ claude：/tmp/rev1/.claude/settings.json：不是合法 JSON：invalid character '}' looking for beginning of object key string（第 4 行第 4 列）（原文未改）
  codex → /tmp/rev1/.codex/config.toml（toml-merge）
     model_provider = magpie
     openai_base_url = http://127.0.0.1:3425/backend-api/codex
     已写入（0600）
     注意：toml-merge 是文本级合并，只改动点名的键，其余行（含注释）保持原样
  ✗ codex：验收没过：codex --version 启动失败：exec: "codex": executable file not found in $PATH，期望退出码 0
  gemini → /tmp/rev1/.gemini/.env（env-append）
     GEMINI_API_KEY = ***
     GOOGLE_GEMINI_BASE_URL = http://127.0.0.1:3425
     已写入（0600）
  ✗ gemini：验收没过：gemini --version 启动失败：exec: "gemini": executable file not found in $PATH，期望退出码 0
  opencode → /tmp/rev1/.config/opencode/opencode.json（json-merge）
     providers.magpie.settings.apiKey = ***
     providers.magpie.settings.baseURL = http://127.0.0.1:3425/v1
     已写入（0600）
     注意：json-merge 会按库的顺序重排键、缩进统一 2 空格；原文在这一步的备份里
  ✗ opencode：验收没过：opencode --version 启动失败：exec: "opencode": executable file not found in $PATH，期望退出码 0

装配结果
✓ 组件：1/1 通过验收（安装与运行这一段没问题）。
✗ 失败（agent 接线）：agent 接线失败 4/4：claude（/tmp/rev1/.claude/settings.json：不是合法 JSON：invalid character '}' looking for beginning of object key string（第 4 行第 4 列）（原文未改））；codex（验收没过：codex --version 启动失败：exec: "codex": executable file not found in $PATH，期望退出码 0）；gemini（验收没过：gemini --version 启动失败：exec: "gemini": executable file not found in $PATH，期望退出码 0）；opencode（验收没过：opencode --version 启动失败：exec: "opencode": executable file not found in $PATH，期望退出码 0）
  **整条链路不算装好**：组件跑起来了，但 agent 没接到网关（退出码 1）。修好后重跑即可，组件会显示「已在位」。
agent 接线：0 通过、4 失败（claude、codex、gemini、opencode）
审计日志：/tmp/rev1/.local/state/ai-station/apply-20261206T174117Z.log（只有时间/步骤/argv/退出码/耗时，不含输出）
状态文件：/tmp/rev1/.local/state/ai-station/apply.state.json（重跑从断点继续）
exit=1
```

### 必改 2：env-append 冲突文案把 key 明文打到终端 —— 已修（两道）

1. **源头**：冲突文案**不再拼任何一侧的值**，只报键名与行号：
   `GEMINI_API_KEY（第 1 行）的值与配方要的不同`。用户原有的旧 key 也一并不再出现。
2. **兜底**：`runner.secrets` 登记本次读到的网关 key，`printf` / `warnf` / 返回给调用方的 `redactError`
   全部先过一遍 `redact()`（替换成 `***`）。漏拼一处也不会打到终端。

测试（全仓、覆盖失败路径，不只是成功路径）：
- `TestEnvAppendConflictPrintsNoValues`（错误里没有网关 key、也没有用户旧 key；要有键名与行号）
- `TestNoKeyPlaintextAnywhere`（5 个子用例：成功 / JSON 解析失败 / env-append 冲突 / 写入失败 / toml 合并；
  断言 stdout、stderr、`Result.Failed`、`Result.AgentsSkipped`、状态目录下**每个文件**都不含 key 明文）
- `TestFullRunNeverLogsKey`（走完整 `Run`：审计日志 `apply-*.log` 与 `apply.state.json` 里都没有 key）

### 必改 3：契约 §2.6 与 §7.4/§7.5 自相矛盾 —— 已改（以 §7.5 为准）

`docs/STACK-CONTRACT.md` §2.6 规则 1 的两个 bullet 换成下面这段（原文「解析后重写、注释与键顺序会丢」已废弃）：

```
   - `toml-merge` / `yaml-merge`：**文本级合并，不是「解析后重写」**（2026-12 复审后改口径，以 §7.5 为准；
     旧版这里写的是「解析后重写、注释与键顺序会丢」，与实现不符，已废弃）。
     只处理**单段、列 0** 的顶层标量键（`key = value` / `key: value`）：点名的整行被替换成新值，
     其余行（注释、空行、缩进、表、数组元素）**逐字节保留**。写不了的形状一律**停手**并指出键名与行号，
     原文一个字节都不动：目标键是多行/集合/下面带嵌套块、同名键出现两次、点号路径（`env.A`）、
     文件看不出是这种格式。边界与对应用例见 §7.5。
     代价只有一条：**被点名那一行的行内注释会丢**（`key = "old" # note` → `key = "new"`）；写前备份，
     输出里也会说明「只改动点名的键，其余行（含注释）保持原样」。
```

顺带全文清掉的过期/误导表述：
- §2.7 / §3 里的「真删在 M6」→ 改成「卸载执行面**仍未实现**」，并新增 **§7.6** 说明 M6 只做到「结构上写不出删数据」；
- `stack uninstall` 预览里那句「（真删在 M6）」同步改掉；
- 代码注释里「未点名的键**一个字节都不该变**」改成「未点名的键与值不变（JSON 是整文件重写，文本层面会重排键/缩进，原文靠备份）」——
  复审指出这句会被下一个人当成验收标准；
- §7.4 标题「三处」→「四处」（表里本来就是四行），并补上降级路径的三处细节（怎么探测 systemd、`enable=false` 不启动、pid 文件与幂等判据）。

### 必改 4：「→ 0600」是假承诺 —— 已修（选「真的 chmod」）

`!changed`（已是目标值）时也**真的执行 `chmod 0600`**，输出写「已 chmod」，并按契约 §2.6 规则 5 把**原权限记进审计日志**；
`--dry-run` 下只说「真跑时会 chmod」，不动权限。测试：`TestWireAgentChmodsEvenWhenNothingToWrite`（断言权限变 0600、
不产生备份、输出有「已 chmod」、审计里有「chmod 0600（原 0644）」）。

### 必改 5：写盘路径补测试 + 软链处理 —— 已补（`daemon/internal/apply/writepath_test.go`）

| 路径 | 测试 | 断言的核心事实 |
| --- | --- | --- |
| install | `TestInstallReleaseBinaryExtractsStripsAndLinks` | 唯一顶层目录被剥掉、落到 `<extractTo>/bin/<name>`、`link` 是符号链接且指向它 |
| install | `TestInstallReleaseBinaryRejectsBadSHAAndLeavesNothing` | sha256 不对时**零落盘** |
| install | `TestApplyComponentSkipsInstallWhenInstalled` | 已在位时**一次下载都不发生**（`Fetch` 里 `t.Fatal`） |
| service | `TestEnsureServiceWritesUnitMatchingContract` | 写出的 unit 与 `RenderUnit` **逐字节相同**；systemctl 顺序 = is-active → daemon-reload → enable --now |
| service | `TestEnsureServiceRefusesToOverwriteDifferentUnit` | 内容不同 → 报错带 `-旧行/+新行`、原文一字节不动、不跑任何 systemctl |
| service | `TestEnsureServiceDegradesWithoutSystemdAndIsIdempotent` | 无 systemd → 不写 unit、pid 文件落状态目录、说清「不随开机自启」、pid 活着不重复启动 |
| service | `TestEnsureServiceNoSystemdEnableFalseDoesNotStart` | `enable=false` 时既不写 unit 也不启动 |
| agents | `TestWireAgentBacksUpAndIsIdempotent` | 只改点名键、备份 0600 且内容=原文、第二次不写不备份 |
| agents | `TestWireAgentStopsOnParseFailure` | 坏 JSON → 报行号、原文不动、不备份 |
| agents | **`TestWireAgentFollowsSymlinkAndKeepsIt`** | 目标是软链 → **链接仍是链接且指向不变**、写到真实 dotfile、备份落在真实目标旁 |
| agents | `TestWireAgentChmodsEvenWhenNothingToWrite` | 见必改 4 |
| agents | `TestWireAgentDryRunSaysWillChmodAndWritesNothing` | dry-run 只说不动 |

软链的行为（新增 **§7.7** 写进契约）：顺着链接读到真实目标，读/备份/写都落在真实目标上，**链接本身保持不动**；
悬空链接写到它将出现的位置；层数上限 16。理由：`fsutil.WriteAtomically` 是「临时文件 + rename」，
rename 到软链路径会把软链换成普通文件——用户会看到「配置改了、仓库里没变、软链没了」。

### 顺带修的一条（复审 §10 标 FAIL 的半个）

纯 `manual` 组件现在也会进收尾的「人工 N 项」列表（原先只在「manual + 可执行 installer 混合」时才填 `Result.Manual`）。

### 仍然没修的（明确记账）

- `verify.kind=command` 的 argv 是裸命令名、按进程 PATH 解析；agent 的 `detect` 却用绝对路径 —— 装在 `/usr/local/bin`
  但 PATH 里没有它时，会出现「detect 说在位、verify 说找不到」的假失败（复审「残余风险 1」）。不在这次 5 条里，未改。
- ~~`--dry-run` 会打印 unit 全文（含 `service.env` 的值）~~ → **已修**（第三轮，见本节末「最后一轮」）：预览里
  `Environment=` / `EnvironmentFile=` 的值一律打码，只留键名。
- tar 解包的相对 `..` 软链穿越、178 MB 全量读内存、服务清单每次重写、`r.sdReady` 不分 scope：
  都按复审「残余风险」留着，没有动。
- `sudo` 下 `HOME` 变 `/root`：**已降级为文档口径**（不再算残余风险）。默认档三件（orca / magpie / 知识库）
  与 agent 接线**全部是用户级、不需要 root**：orca 与 magpie 的配方 `requiresRoot: false` 且 manager 是 `systemd-user`，
  知识库只是建目录；`sudo -n --` 前缀只在 `requiresRoot: true` 时才会加，而内置配方里没有这种组件。
  也就是说这条**只会发生在用户主动用 `sudo` 跑 `apply` 的时候**。已在 `docs/STACK-CONTRACT.md` §7.1 与
  `ai-stationd stack apply --help` 里写明「用你自己的账号跑，别用 sudo」。

### 最后一轮（第三轮）：`--dry-run` 打印 unit 时 env 的值打码

规格原文：「key 绝不进日志、不进进度输出、不进 `--dry-run`（打码 `***`）」。此前 `--dry-run` 会把 unit 全文打到终端，
`Environment="MAGPIE_WEB_KEY=…"` 里的值就跟着出去了——这是**唯一**一条 key 泄漏路径（用户把 dry-run 输出贴进 issue 就没了）。

**做法**：新增 `maskUnitEnvValues`（`daemon/internal/apply/service.go`）：预览 unit 时把 `Environment=` 与
`EnvironmentFile=` 的**值**换成 `***`、键名保留，其余行（`ExecStart`、`WorkingDirectory`、`[Unit]` 段）原文照打；
**真写盘的 unit 仍是原文**（systemd 要读真值）。另外，名字看起来像凭据（`*KEY*` / `*SECRET*` / `*TOKEN*` /
`*PASSWORD*`）的 `service.env` 值会登记进 `runner.secrets`，将来任何一处输出带出来都会被 `redact()` 兜住。

真机 dry-run（临时配方，unit 里带一个 secret env；`enable=false`，所以只预览不启动）：

```
$ HOME=/tmp/m6envsb ai-stationd stack apply --stack m6env --recipes /tmp/m6env --dry-run
...
[1/1] m6env —— M6 验收：unit 里带一个 secret env
  · [m6env/service] 写 unit m6env.service（/tmp/m6envsb/.config/systemd/user/m6env.service）
      写   : /tmp/m6envsb/.config/systemd/user/m6env.service
      | [Service]
      | Type=simple
      | ExecStart=/usr/bin/sleep 300
      | Environment="MAGPIE_WEB_KEY=***"
      | Environment="PATH=***"
      | Restart=on-failure
...
$ grep -c 'sup3r-s3cret-web-key'   # 0
$ grep -c 'MAGPIE_WEB_KEY=\*\*\*' # 1（键名可见）
```

测试：`TestMaskUnitEnvValues`（引号/非引号/一行多赋值/`EnvironmentFile` 全覆盖，其余行不动）、
`TestDryRunMasksUnitEnvironmentValues`（走 dry-run：输出里有 `MAGPIE_WEB_KEY=***`、grep 不到 secret、
`ExecStart` 原样；同一份配方**真跑**时落盘的 unit 里必须是**真值**、屏幕输出里仍不出现）。
