# 装配契约（STACK-CONTRACT）

> 状态：**M5 + M6 已落地**。`plan` / `status` 只读；`apply`（真的装、生成 unit、写 agent 配置）已实现，
> 参数与产物的实际形状记在 §7（M6 提案落地后回填）。
> 当前形状覆盖四块：**怎么跑**（§2.1.1 `service`）、**怎么接**（§2.6 `agents/`）、
> **知识库长什么样**（§2.7）、**apply 怎么执行**（§7）。

## 0. 这个契约解决什么

AI Station 现在的边界是「只读观测 + 白名单动作」：装完只得到一块仪表盘，
**工作流本身还得用户自己搭**。装配层要补的就是这一段：

```
选档位 → 出计划（plan）→ 如实报现状（status）→ M6：受控执行 → 自动登记进服务清单 → 自检证明能用
```

目标一句话：**让一个陌生人在一台干净的 Linux 上，从「什么都没有」到「Orca 能连、模型能答、
知识库能查」**，中途不需要自己拼组件安装命令，也不需要自己想「装完怎么跑、agent 怎么接」。

非目标（明确不做）：

- 不做通用配置管理（不当 Ansible / Nix）；一次装好即可，后续升级交给各组件官方渠道。
- 不做容器编排（不引入 k8s / compose 栈）；docker 只用来跑单容器组件。
- 不接管用户已有的服务；配方只看「有没有、活没活」，不改造别人装好的东西。
- 不做任意命令执行——见第 4 节的硬边界。

## 1. 默认档位：`orca`（三件）

产品默认档是 `recipes/stacks/orca.json`（`--stack orca`，也是不传参数时的默认）：

| # | 组件 | 角色 | 形态 | 端口 | 一句话 |
| --- | --- | --- | --- | --- | --- |
| 1 | `orca` | 必需 | user + systemd-user | 6768 | 工作台 host：仓库 / worktree / 终端 / agent 会话 |
| 2 | `magpie` | 必需 | user + systemd-user | 3430 | 模型网关：所有 agent 只认一个地址 |
| 3 | `kb` | 必需 | paths（零服务） | — | markdown 知识库目录：agent 用 `rg` 直接读 |

> 默认装配 = **orca（工作台）+ magpie（模型网关）+ 一个 markdown 知识库**，三件全部来自公开渠道；
> 装配完还会把本机已装的 agent 接到网关上（M6）。**不装向量库、不装 embedding 模型**——
> 知识库是文件，agent 直接读。

`minimal` 档只有 `ai-stationd`（先把仪表盘跑通，防呆用）。

原来的七件收成三件：删掉 ollama / qdrant / litellm / caddy / restic（留着是噪音——默认链路不需要
在本机跑模型，也就不需要向量库和 embedding），`ai-stationd` 挪出默认档（它是执行者本身，不是装配
对象），`orca` 保留。

两个**可选**知识库放在非默认档里，各自的 `notes` 写清了代价（见 §2.7）：

| 配方 | 形态 | 代价 |
| --- | --- | --- |
| `recipes/kb-silverbullet.json` | docker | 多一个常驻进程；内容仍是 markdown |
| `recipes/kb-memos.json` | docker | 内容进 SQLite，agent 只能走 API 读 |

**用户搭配其他项目**：把配方文件放进自己的目录，用 `--recipes <dir>` 或环境变量
`AI_STATION_RECIPES=<dir>` 追加；同 `id` 覆盖内置，`<dir>/stacks/*.json` 追加档位。
agent 配置同理：`--agents <dir>` / `AI_STATION_AGENTS=<dir>`。
配方是数据不是代码——用户能加组件，但加不出新的执行能力（第 4 节）。

## 2. 数据模型

### 2.1 组件配方 `recipes/<id>.json`

```json
{
  "schemaVersion": 1,
  "id": "kb",
  "title": "markdown 知识库（默认，零服务）",
  "kind": "paths",                 // system | user | docker | binary | paths
  "desc": "知识库就是一个目录：markdown 文件 + 一份索引 README",
  "requiresRoot": false,
  "sizeMB": 0,                     // 只算二进制，不含模型权重与数据
  "ports": [],
  "dependsOn": [],                 // 先装谁；走拓扑排序，成环直接拒绝
  "detect": { "dir": "~/ai-workstation/kb", "dirSuffix": ".md", "dirMinFiles": 1 },
  "install": [ { "installer": "paths", "paths": ["~/ai-workstation/kb"] } ],
  "verify": [ { "kind": "path", "path": "~/ai-workstation/kb" } ],
  "uninstall": { "installer": "paths", "paths": ["~/ai-workstation/kb"] }
}
```

`schemaVersion` 不认的版本**直接拒绝**，不猜、不降级解析。

### 2.1.1 `service` 块：装完之后怎么让它真在跑（可选，但 orca / magpie 必须有）

没有这一块，装配只到「装包」：二进制在磁盘上，但没在跑、开机也不起。

```json
"service": {
  "manager": "systemd-user",          // systemd-user | systemd-system | none
  "unit": "orca-serve",             // 不带路径；带不带 .service 都行
  "exec": "~/.local/bin/orca-ide",  // 绝对路径或 ~ 开头，**不许裸命令名**
  "args": ["serve", "--port", "6768"],
  "env": { "PATH": "<启动时的 PATH>" },
  "enable": true
}
```

语义（M6 照此执行，逐条都是可实现的硬规则）：

- `manager: systemd-user` —— 生成 `~/.config/systemd/user/<unit>.service`；`systemd-system` 写 `/etc/systemd/system/`。
- **`unit` 规范化**：配方允许 `orca-serve` 或 `orca-serve.service` 两种写法，M6 一律写
  **`<unit>.service`**（已经带后缀就不重复加）。`plan` 对外显示的也是规范化后的名字，两种写法不会
  出现两份不同的输出。
- **`enable: true`** = 写完 unit 后 `systemctl --user daemon-reload && enable --now`（开机自起并立即启动）；
  **`enable: false`** = 只写 unit + `daemon-reload`，**不 enable、不启动**（用户自己决定什么时候起）。
  不存在「enable=false 就不写 unit」这第三种解释。
- `manager: none` —— 不靠服务管理器常驻（容器自带 `restart` 策略，或这本身就不是服务）。
- **`exec` 必须指向 `install` 真正落地的那个文件**：`release-binary` 装出来的东西 = `link` 指的路径，
  `exec` 就得是同一个路径。装的和跑的不是同一个，等于没装。exec 必须是绝对路径（或 `~` 展开后的绝对路径），
  **不许裸命令名**——PR #18 复审实测过，清空 PATH 后探测从 4/4 掉到 2/4（user unit 不继承登录 shell 的环境）。
  路径里**不许出现 `..` 段**（`~/../../etc/passwd` 能绕过「只在自己家目录里写」的假设）。
- **`env.PATH` 必须显式写出**。值是占位符 `"<启动时的 PATH>"`，M6 生成 unit 时替换成当时的 PATH：
  配方里写死别人的 PATH 会在另一台机器上错，不写则 exec 自己再去调 `git` / `node` 时直接失败。
  **`env` 的值在 plan 的任何输出里都不出现**（`plan` / `--json` 只给键名，值一律打码）：真机上
  magpie 的 unit 就带 `MAGPIE_WEB_KEY`，终端回滚缓冲与日志里不该有它。
  同一条也管 `apply`：**`--dry-run` 打印 unit 全文时，`Environment=` 与 `EnvironmentFile=` 的「值」一律打码成
  `***`、只留键名**（`Environment="MAGPIE_WEB_KEY=***"`），其余行（`ExecStart` / `WorkingDirectory` / `[Unit]` 段）保持原文；
  **真写盘的 unit 是原文**（systemd 要读到真值）。
- `args` 里不允许空白与 shell 元字符（`;` `|` `$` `` ` `` 引号等）：args 本来就是分开的 argv，
  出现这些字符说明写的人脑子里还是 shell 字符串，加载阶段直接拒。
- **args 里唯一允许的占位符是 `@LAN_ADDRESS@`**（本机局域网地址）。orca 的 LAN 配对需要
  `--pairing-address <局域网地址>`，而这个地址不能写进仓库；M6 装配时替换，取不到时用 `127.0.0.1`
  并在输出里说明「只本机能配对」。别的 `@…@` 一律拒绝。

### 2.2 `detect`：怎么判断它已经在本机（至少给一条）

| 字段 | 含义 | 判定 |
| --- | --- | --- |
| `binary` | PATH 里的可执行名 | 找到 = 在位；`versionArgs` 给了就顺手取版本 |
| `unit` + `unitScope` | unit 名；`system`（默认）/ `user` | `systemctl [--user] is-active` = `active` 才算在位 |
| `container` | docker 容器名 | `docker inspect -f {{.State.Running}}` = `true` |
| `port` | 回环端口 | **只作证据，不作「已装」判据**（可能是别的进程） |
| `dir` + `dirSuffix` + `dirMinFiles` | 目录（绝对或 `~/` 开头）；可选后缀与最少文件数（默认 1） | 目录存在且里面至少 `dirMinFiles` 个匹配文件才算在位；隐藏项不算内容 |

本机没有 systemd / docker 时，对应判据**如实说「跳过」**，不假装「未安装」——
这与 `docs/API-CONTRACT.md` §10 的 `skip` 语义一致。

### 2.3 `install` / `uninstall`：installer 枚举（v1 只有五种）

| `installer` | 必填字段 | 说明 |
| --- | --- | --- |
| `package` | `apt` / `dnf` / `pacman` 至少一个 | 走发行版包管理器；缺该发行版的包名就报「本发行版无此包」 |
| `release-binary` | `repo`、`asset`（含 `{arch}`）、`archMap`（必须覆盖 amd64/arm64）、`format`、`extractTo` 或 `link`；可选 `sha256Asset` | 从 GitHub Release 取。**下载必须带超时 / 重试 / `file://` 兜底**（v0.6.3 的口径），不许再出现静默挂住 |
| `docker-image` | `image`、`container`（安装时两者都要；卸载只要 `container`）；可选 `ports` / `volumes` / `restart` | 单容器组件。没有 docker = 前提缺失，**不去替用户装 docker** |
| `paths` | `paths` | 用于「只建目录」的组件（知识库）与卸载：安装时建路径，卸载时删这些路径 |
| `manual` | `doc` 或 `why` | 上游没有无人值守方式时如实标「人工」，plan 里单独计数，M6 不执行 |

`format` 只能是 `bin` / `tar.gz` / `tar.zst` / `tar.xz`。`{arch}` 按 `archMap` 映射
（Orca 用 `x64`，别的上游可能叫 `amd64` 或 `x86_64` —— 各家命名不统一，映射写在配方里）。

### 2.4 `verify`：装配完成的定义

**「命令返回 0」不算完成，验收过了才算。** 判据四种：

- `{"kind":"tcp","port":N}` — 回环端口可连；
- `{"kind":"http","url":"…","expectStatus":200,"bodyContains":"\"ok\":true"}` — 状态码对**且**响应体含指定片段（`bodyContains` 用来挡「404 页 / 静态站 / 别人的服务冒充」）；
- `{"kind":"command","argv":["orca-ide","--version"],"expectExit":0}` — 跑一条固定 argv（不走 shell）；
- `{"kind":"path","path":"~/ai-workstation/kb"}` — 目录存在且可读（markdown 知识库的判据）。

### 2.5 档位 `recipes/stacks/<id>.json`

```json
{ "schemaVersion": 1, "id": "orca", "title": "以 Orca 为工作台（默认档：三件）", "desc": "…",
  "components": [ { "id": "orca", "role": "required" },
                  { "id": "magpie", "role": "required" },
                  { "id": "kb", "role": "required" } ] }
```

`role` 只能是 `required` / `recommended` / `optional`。**顺序即人的意图**：依赖总排在
依赖者之前，同层按档位里的书写顺序；档位没写但被 `dependsOn` 引用的组件会被补进计划，
角色标 `dependency`。

v1 只有两个档：`minimal`（只有 `ai-stationd`，防呆）与 `orca`（上面三件）。
可选知识库（`kb-silverbullet` / `kb-memos`）**不建档**：想要就用自己的 `stacks/*.json` 点名，
或直接把当前档改成指向它。

### 2.6 `agents/` 配方族：怎么把 agent 接到网关上

新目录 `agents/`，一份文件一个 agent。它是**数据不是代码**，与 recipes 同规矩：
用户目录里的 agent 配方不允许 `command` 判据。

```json
{
  "schemaVersion": 1,
  "id": "claude",
  "title": "Claude Code",
  "desc": "Anthropic 官方 CLI：base_url / token 从 settings.json 的 env 里读",
  "detect": { "binary": "claude", "binaries": ["/usr/local/bin/claude", "~/.local/bin/claude"] },
  "configure": {
    "format": "json-merge",          // json-merge | toml-merge | yaml-merge | env-append
    "path": "~/.claude/settings.json",
    "set": {
      "env.ANTHROPIC_BASE_URL": "{{gateway.baseUrl}}",
      "env.ANTHROPIC_AUTH_TOKEN": "{{gateway.key}}"
    }
  },
  "verify": [ { "kind": "command", "argv": ["claude", "--version"], "expectExit": 0 } ]
}
```

内置六份：`claude` / `codex` / `gemini` / `qwen` / `opencode` / `aider`，按本机真实配置位置写。

**合并语义（M6 照此执行）——这是整个契约里最危险的部分，逐条定死：**

1. **只改 `set` 里点名的键；未点名的键与值一律不动**。文本层面（注释、顺序、缩进）按格式分别定死，
   **不写「尽量」**——「尽量」M6 没法实现，也没法验收：
   - `json-merge`：严格 JSON（`encoding/json`）。**不接受 `//` 注释与尾逗号**，遇到就算「解析失败」
     （规则 4），不猜、不剥注释。重写时缩进统一 2 空格、键顺序按库的顺序（不保证与原文一致），
     所以**原文靠备份保留**，输出里要告知这一点。
   - `toml-merge` / `yaml-merge`：**文本级合并，不是「解析后重写」**（2026-12 复审后改口径，以 §7.5 为准；
     旧版这里写的是「解析后重写、注释与键顺序会丢」，与实现不符，已废弃）。
     只处理**单段、列 0** 的顶层标量键（`key = value` / `key: value`）：点名的整行被替换成新值，
     其余行（注释、空行、缩进、表、数组元素）**逐字节保留**。写不了的形状一律**停手**并指出键名与行号，
     原文一个字节都不动：目标键是多行/集合/下面带嵌套块、同名键出现两次、点号路径（`env.A`）、
     文件看不出是这种格式。边界与对应用例见 §7.5。
     代价只有一条：**被点名那一行的行内注释会丢**（`key = "old" # note` → `key = "new"`）；写前备份，
     输出里也会说明「只改动点名的键，其余行（含注释）保持原样」。
   - `env-append`：**文本级追加两行**（`KEY=value`），不动任何既有行，所以注释天然保留；
     同名键已存在且值相同就跳过（幂等），值不同则报冲突停手（不静默改用户的环境变量）。
2. 写前**备份**成 `<path>.bak-<UTC 时间戳>`，模式 0600；
3. **幂等**：目标键已是目标值就不写、不备份；
4. **解析失败就停手**：文件存在但解析不出（JSON/TOML/YAML 坏）→ 报错并指出文件与行，
   **绝不「当空的」覆盖**；
5. 文件不存在则创建（含父目录），模式 0600。**文件已存在时的权限**：如果这次要写的值里含
   `{{gateway.key}}`，先把文件权限收紧到 0600（原权限记进日志）——本机 `~/.gemini/.env` 就是 0644
   且里面放着 key；不含 key 的值则**保持原权限**，不改用户已有文件的模式；
6. 新键以**点号路径**表达（`env.ANTHROPIC_BASE_URL` = 在 `env` 对象里设子键）；
   `env-append` 例外：键就是环境变量名本身（**单段**，加载阶段校验，写 `a.b` 会被拒）；
7. `{{gateway.baseUrl}}` / `{{gateway.key}}` 由装配时从 magpie 读出填充，**来源写死在这里**：
   - **key**：`~/.config/magpie/caller-keys.json`（JSON 数组，条目形如
     `{"id":…,"name":…,"lan":true,"secret":"…"}`）。选取规则：**`lan: true` 且 `secret` 非空的第一条**；
     没有这种条目时取**第一条 `secret` 非空的**；一条都没有则报错停手。
   - **权限校验**：该文件必须是当前用户所有、且 **mode 0600**（组/其他位必须为 0）。不满足就停手报错，
     **不读内容、不降级**。
   - **baseUrl**：`http://127.0.0.1:3425`（magpie 网关的默认端口；同一进程的 web 页面在 3430）。
     配方 `service.args` 里若显式出现 `--gateway=<host:port>`，以它为准。
   - **失败处理**：magpie 没装 / key 文件不存在 / 没有可用条目 → **只跳过 agent 接线**，在结果里说清
     「服务装配完成，agent 未接线（原因）」；不因此把整次装配判失败。
   - **`key` 绝不进日志、不进 `stack plan` 输出、界面只显示打码**。

校验（加载阶段就拒，不静默降级）：

- `format` 枚举；`path` 必须是绝对路径或 `~/` 开头，且不许出现 `..`；
- `set` 的键是合法点号路径（字母数字下划线连字符）；
- `set` 的值里只允许 `{{gateway.baseUrl}}` / `{{gateway.key}}` 两种占位符，其它 `{{…}}` 一律拒绝；
  占位符后面可以接字面量（codex 的 base_url 就需要 `{{gateway.baseUrl}}/backend-api/codex`）；
- `id` 唯一（重复直接拒，不猜该听谁的）；
- `verify` 只有 `command`（仅内置）与 `presence`（只看目标文件在不在，用户配方可用的唯一一种）。

**这一版只定形状**：6 份配方 + 加载与校验 + 在 `stack plan` 里以「配置」形态出现在尾部独立区块
（**不是安装步**），**不写任何文件**。

`agents` 区块**不随档位变化**：它描述的是「本机已装的 agent → 网关」这条接线，跟这一档装几件无关
（`minimal` 档也会列）。所以它的前提是**网关得存在**：默认档 `orca` 里有 magpie；用别的档位时，
要么自己已经有网关，要么先把这个档补上。

### 2.7 知识库的三种形态：默认零服务

| 配方 | 形态 | 内容在哪 | 谁读得懂 |
| --- | --- | --- | --- |
| `kb`（默认档） | `paths`，只建目录 | `~/ai-workstation/kb` 下的 `.md` | agent 用 `rg` 直读；Obsidian 可选 |
| `kb-silverbullet` | docker，端口 3000 | 容器卷里的 `.md` | 仍是 markdown，但要多一个进程 |
| `kb-memos` | docker，端口 5230 | SQLite（`memos-data` 卷） | **只走 API**，`rg` 读不到 |

`kb` 的判据：`detect.dir` = 目录存在且至少 1 个 `.md`；`verify` = 目录可读。
`.obsidian/` 不预建：Obsidian 打开目录会自己建。

**索引模板是结构字段，不是 notes 里的一句话**：

```json
"templates": [ { "from": "kb/README.md", "to": "README.md" } ]
```

`from` 是内置模板名，模板文件被 `//go:embed` 进二进制（`ReadTemplate` 读得到，有测试钉住）——
打包后在目标机器上没有源码树，只写在 notes 里的模板等于不存在。v1 只允许 `kind: paths` 的组件带模板。

**卸载（这是最容易出数据事故的一步）：**

- **通则：`kind: paths` 的组件，卸载永不删除用户数据。**
- `kb` 的卸载用专门的 installer：

  ```json
  "uninstall": { "installer": "templates", "paths": ["~/ai-workstation/kb"], "files": ["README.md"] }
  ```

  - `files`：我们放进去的文件，**只有内容与内置模板逐字节一致时才删**（用户改过就是用户的）；
  - `paths` 只用来**定位目录**并生成保留提示，**永不当删除目标**；
  - 目录本身：只有删完模板后**仍然是空目录**才删；非空一律保留；
  - 输出必须包含一句：**「知识库目录保留了你的笔记：<路径>」**。
- `paths` installer（普通组件用）的语义仍然是「删这些路径」，但**不许**用在 `kind: paths` 的组件上
  （加载阶段就拒），所以「删知识库目录」在结构上就写不出来。
- `stack uninstall` 是**只读预览**：把「会停什么、会删什么、会保留什么」摊开，不执行删除。
  卸载执行面**仍未实现**（M6 已完成，但没有做卸载；M6 落实的是「结构上写不出删数据」——
  见 §2.7 末段与 §4.5）。

## 3. CLI（M5 已实现，只读）

```sh
ai-stationd stack list      [--recipes DIR] [--json]   # 可用档位（字段与 GET /api/stack 的 availableStacks 同一份，见 docs/API-CONTRACT.md §13）
ai-stationd stack plan      [--stack orca] [--recipes DIR] [--agents DIR] [--json]
ai-stationd stack status    [--stack orca] [--recipes DIR] [--json]
ai-stationd stack uninstall [--stack orca] [--recipes DIR] [--json]   # 只读预览，不删任何东西
ai-stationd stack apply     [--stack orca] [--recipes DIR] [--agents DIR] [--only id,...] [--dry-run] [--yes]  # M6：真装，见 §7
```

- `plan`：打印有序步骤、安装方式、端口、体积、依赖、**运行方式（service）**、验收判据、备注；
  尾部单独一块「配置」列出 `agents/` 的六份（写入哪个文件、按哪种方式合并、改哪些键，key 打码）。
  `--json` 给结构化同一份数据，agent 配置在 `agents` 字段里（与 `steps` 并列，不混入安装步）。
- `status`：逐组件探测并列出证据（二进制路径 / unit 状态 / 容器状态 / 端口应答 / 版本）。
  退出码：`0` = 必需组件都在位；`1` = 有必需组件缺失或参数/配方错误；`2` = 用法错误。
- `uninstall`：**只读预览**——按依赖倒序列出每个组件「会停什么 unit、会删什么、会保留什么」，
  知识库那句「知识库目录保留了你的笔记：<路径>」必定出现。**不执行删除**：卸载执行面还没做
  （M6 只做到「删数据这件事在结构上写不出来」，见 §7.6）。
- `apply` 是唯一的执行面（M6）：无 `--yes` 且非 tty 时直接退出 2（不猜）；`--dry-run` 只打印不执行；
  退出码 `0` 全成功 / `1` 有失败或必需缺失 / `2` 用法或配方错误。细节见 §7。
- 同一份数据的 HTTP 面（桌面端「装配」页用）：`GET /api/stack` 与 `GET /api/stack/status`，
  形状见 `docs/API-CONTRACT.md` §13；`status` 在 HTTP 面有 10 秒缓存，`plan` 不缓存。
  两个端点都只读，与 CLI 共用 `BuildPlan` / `recipeStatus` / `Verify`，不另算一遍。
  `GET /api/stack` 的每个 step 带 `service`（env 只有键名）、响应体带 `agents`（配置区块），
  与 `stack plan --json` 是同一份数据——界面能看到「运行」与「配置」两类信息，不用另算。

## 4. 安全边界（不可协商）

1. **配方里没有任何 shell 字符串**。installer 是枚举，参数是结构化字段；`service.args` 也不允许
   空白与 shell 元字符。

   **执行能力的边界由「配方来自哪里」决定**（这是上面那句「不能扩出新的执行能力」的准确表述）：

   - **内置 `recipes/`**（`//go:embed` 进二进制，随发版分发，等价于代码）：允许 `verify.kind=command`，跑的是配方里写死的 argv。
   - **用户目录**（`--recipes <dir>` / `AI_STATION_RECIPES`，也能由 HTTP 的 `?recipes=` 指定；只做追加与同 `id` 覆盖）：**只能是数据**，不允许 `verify.kind=command`。命中就整份拒绝并说明是哪份文件的第几条判据（`400`，不静默降级）；执行阶段还有一道闸门，即使绕过加载也不会跑用户定义的 argv，`status` 里那条判据显示为不通过并注明「用户配方不允许 command 判据」。
   - 用户配方同 `id` 覆盖内置时**不继承**内置的来源戳：覆盖成用户配方就失去 command 资格（自己签发执行能力这条路是封死的）。
   - 因此「配方目录」是运维信任边界：谁能让 daemon 读某个目录，谁就决定了它会执行哪些**内置** argv；用户目录本身永远只贡献数据。
2. **执行面（M6）也不走 shell**：`exec.CommandContext(argv...)`，没有 `sh -c`，不拼接。
3. **root 只按需拿**：`requiresRoot` 的组件由一次性提权会话执行（`sudo` 一条固定命令），
   daemon 自身仍按 `packaging/ai-stationd.service` 里的最小 caps 运行，不常驻 root。
4. **凭据不落配方、不落日志**：网关 key 这类只进 `config.json`（0600）或独立配置文件，
   plan / status / 审计日志里一律打码。`agents/` 的 `{{gateway.key}}` 在 plan 输出里显示为 `***`——
   地址要看得见，key 不落回滚缓冲。
5. **只动自己装的东西**：`uninstall` 只删配方里写明的路径/容器/包；不猜、不递归删。
   **`kind: paths` 的组件（知识库）永不删用户数据**：卸载只能用 `templates` installer，
   只删「我们放进去且内容仍是模板原样」的文件；目录非空就保留（契约 §2.7）。
6. **幂等 + 可续跑**：每步先 `detect`，在位就跳过并打印「已在位」；失败非零退出，重跑从断点继续。

## 5. 与既有契约的关系

- 装配完成后把组件写进服务清单（`servicesPath` 指向的 JSON，字段见 `docs/API-CONTRACT.md` §9），
  于是总览页 / 服务矩阵 / 日志 / 白名单重启**立刻可用**——装配不是另起一套，是给观测层喂数据。
- 装配的成功判据与 `GET /api/selftest`（§5）同源：例如「知识库真能查到」这类用例，
  从「用户自己配 selftestBin」变成「装完自动带上」。
- 参考清单 `config/stacks/stack-*.json`（观测用）与 `recipes/`（安装用）**是两件事**：
  前者说「该有哪些服务」，后者说「怎么把它装出来」。M6 落地时由 recipe 生成前者。
- `agents/` 配方与 recipes 平行：前者说「怎么把 agent 接到网关」（改哪个文件的哪些键），
  后者说「装什么、怎么跑」。两者都是数据，都不带 shell 字符串。

## 6. 里程碑

| 阶段 | 内容 | 验收 |
| --- | --- | --- |
| **M5（已完成）** | 本文件 + `recipes/` + `stack list/plan/status` | 干净机器上 `plan` 出默认三件、`status` 如实报未安装；`go test ./...` 绿 |
| **M6（已完成）** | `apply`：受控执行器逐 step 幂等安装、超时重试、日志落 `~/.local/state/ai-station/`、失败非零；**并完成「串起来」两件事**：按 `service` 块生成 unit（`@LAN_ADDRESS@` 与 `env.PATH` 在装配时替换）并按 `enable` 决定是否 `enable --now`、按 `agents/` 配方把已装 agent 接到网关（key 从 `~/.config/magpie/caller-keys.json` 取，0600 校验）| 干净 `ubuntu:24.04` 容器里从零装到 `status` 全 ✓、`verify` 全过，且 `orca` / `magpie` 都在跑、任一 agent 能请求到模型 |
| **M7** | 桌面端「装配」页：选档 → plan 预览（含「配置」区块）→ 复制那条 sudo 命令 → 回来刷状态 | 界面能跑完一次真实装配 |

M7 的具体参数不在本文件里写死：桌面端「装配」页的交互，等 M7 提案时再定。
M6 落地后的实际形状（CLI、状态/日志文件、unit 模板、以及契约没写清处的选择）见 §7。

## 7. M6 落地后的实际形状（apply）

契约把「怎么跑 / 怎么接 / 知识库形态」的形状定死了，但把 `apply` 的参数留到这里定。以下是**已经实现**的那一份，
`ai-stationd stack apply --help` 与代码（`daemon/internal/apply`）都以本节为准。

### 7.1 四段式与失败语义

**用你自己的账号跑，别用 `sudo` 跑 `apply`**：`sudo` 会把 `HOME` 变成 `/root`，于是装到 `/root/.local`、
unit 写到 `/root/.config/systemd/user`、agent 配置写进 `/root/.claude/...`——全部装给了 root，你自己的账号什么也没有。
默认档（orca / magpie / 知识库）与 agent 接线**都是用户级、不需要 root**；只有配方里 `requiresRoot: true` 的组件
才会对单条命令加 `sudo -n --`（内置配方没有这种组件）。

每个组件固定四段：**detect → install → service → verify**。

- `detect` 在位 → 打印证据并**跳过 install**（不重复下载/解包），随后仍会走 service（补齐 unit）与 verify；
- `verify` 不全绿 ⇒ 这个组件失败，**本次装配立即停**，依赖它的组件不再继续，退出码 `1`；
- 全部 `install` 都是 `manual` 的组件：打印「人工」，**不算失败**，结束时单独提醒「人工 N 项」；
  这类组件**不跑 service、也不跑 verify**（没有东西可验，跑了必然红——那等于用一个伪判据把装配判死）；
- 失败组件**不会**出现在状态文件里（状态文件 = 已经验收通过的东西）。

### 7.2 状态与日志

| 文件 | 模式 | 内容 |
| --- | --- | --- |
| `~/.local/state/ai-station/apply.state.json` | 0600 | 已完成组件 + 已完成 agent + 时间戳（重跑时用来提示「上次跑到哪」；**跳过安装的判据始终是 detect，不是这个文件**） |
| `~/.local/state/ai-station/apply-<UTC>.log` | 0600 | 每次运行一个文件，一行一条：`时间 ⇥ 步骤 ⇥ argv ⇥ 退出码 ⇥ 耗时`，**不记输出**（输出里可能有 token） |

`$XDG_STATE_HOME` 优先。

### 7.3 unit 模板

`systemd-user` 写到 `~/.config/systemd/user/<unit>.service`（`systemd-system` 写 `/etc/systemd/system/`，要 root）：

```ini
# 由 ai-stationd stack apply 按配方 recipes/<id>.json 的 service 块生成。
# 手改这个文件会在下次装配时被判成「与配方不一致」：要改就改配方。
[Unit]
Description=<配方 title>
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=<exec> <args…>
Environment="PATH=<装配时的 PATH>"
Restart=on-failure
RestartSec=5s

[Install]
WantedBy=default.target
```

`@LAN_ADDRESS@` 取**默认路由那块网卡**的私有 IPv4（不是「排序第一个私有地址」：这台机器上 10.66.66.1 是隧道地址），
取不到时用 `127.0.0.1` 并在输出里说明「只本机能配对」。

**`--dry-run` 打印这份 unit 时，`Environment=` 的值打成 `***`**（只留键名），其余行原样——见 §2.1.1。
**已有 unit 且内容不同 → 不覆盖，报错并给出行级差异**（`--dry-run` 下只提示「真跑会拒绝」，不判失败）。
这是**要的行为，不是缺陷**：本机 `~/.config/systemd/user/{orca-serve,magpie}.service` 是主人自己维护的，
装配不该悄悄把它换成配方版本。想用配方那一份，自己删掉或改一致，再重跑。

### 7.4 契约没写清、M6 必须自己定的四处（都写进代码注释与本表）

| 情形 | M6 的选择 | 理由 |
| --- | --- | --- |
| 本机没有可用的 `systemd --user`（容器） | **明确降级**：不写 unit，直接按 `exec` + `args` 后台拉起，输出里说明「不随开机自启」。细节：<br>① 怎么判断「没有 systemd」：`systemctl [--user] show-environment`，到得了 manager 才算有（`is-system-running` 在 degraded 状态下也非 0，会误判）；<br>② `enable: false` 时**既不写 unit 也不启动**（与有 systemd 时的语义一致：只写 unit 不 enable）；<br>③ 幂等靠 `<状态目录>/<unit>.pid` + `signal 0` 探活：pid 还活着就打印「已在运行」、不重复起；进程日志落 `<状态目录>/<unit>.log` | 契约只写了「systemd-user → 生成 unit」，没说本来就没有 systemd 时怎么办；不降级的话干净容器里 `apply` 必失败、也无法验收 |
| `toml-merge` / `yaml-merge` | **文本级合并**（详见 §7.5）：只处理**单段、列 0** 的顶层标量键（`key = value` / `key: value`）；其余行（注释、空行、缩进、表）**逐字节保留**；写不了的形状一律**停手**、原文不动 | `go.mod` 零依赖是硬线，标准库没有 TOML/YAML；自己写完整解析器写坏了是用户配置的数据事故。文本级合并能证明「只改点名的键」，比「解析后重写」更保守（注释都不丢） |
| `release-binary` 的 `tar.zst` / `tar.xz` | **加载能过、执行时明确拒绝**，提示改用 `bin` / `tar.gz` | 标准库没有 zstd/xz，调外部 `tar` 等于把「能不能装」押在目标机器装了什么；宁可说清楚 |
| `orca` 配方的 `verify` 原来是「`GET /` 200 且响应体含 `Orca Web`」 | M6 实测后改成 **`tcp 6768` + `orca-ide --version`** | server-only tarball 的 `orcad` 只提供 WS 中继（`GET /` 一律 404，`orcad/out` 里只有 `cli` 与 `mobile-web`），旧判据只对桌面版安装成立、对这条配方装出来的东西**永远不成立**——不改就会在干净机器上永远装配失败 |


### 7.5 `toml-merge` / `yaml-merge` 的准确边界（逐条对应代码与测试）

实现：`daemon/internal/apply` 的 `mergeFlatText`；测试：`mergeFlatText*` 系列（下表的每一行都有对应用例）。

| 行为 | 具体是什么 | 测试 |
| --- | --- | --- |
| 注释 | **不会丢**（只替换点名的整行、其余行不碰） | `TestMergeTOMLKeepsCommentsAndOtherLines`、`TestMergeYAMLUpdatesOnlyPointedKey`、`TestMergeFlatTextKeepsEveryOtherLineByteIdentical` |
| 缩进 | 未点名的行**一个字节都不变**（含缩进的数组元素、嵌套块、表里的键）；被点名的行重写成列 0 的 `key = value` / `key: value`，缩进的同名行不算目标（不会被改） | 同上 |
| 键的顺序 | 未点名的行保持原顺序；新键插在「最后一条顶层内容之后」：TOML 在**第一个 `[table]` 之前**（写在表后面会变成那个表的键），YAML 在文末 | `TestMergeTOMLAppendPlacement` |
| 幂等 | 第二次跑一个字节都不变（不重复追加、不重排） | `TestMergeFlatTextIsIdempotentAfterAppend` |
| 点号路径（`env.A`） | **停手**并说明「文本级合并只支持单段顶层键」——把 `a.b` 当字面键名写进顶层是错的语义，不猜 | `TestMergeFlatTextRejectsDottedKey` |
| 目标键的值是多行 / 集合 / 下面带嵌套块 | **停手**，错误里给键名与行号 | `TestMergeYAMLRefusesNestedBlock`（`第 1 行`） |
| 同名键出现两次 | **停手**，错误里给两处行号 | `TestMergeTOMLRefusesDuplicateKey` |
| 文件看不出是这种格式 | **停手**，不往陌生文件里追加（这种情况没有「具体某一行」可指，错误里不撒谎说行号） | `TestMergeFlatTextRefusesWrongFormat` |
| 空文件 | 直接写出（`TestMergeFlatTextCreatesWhenEmpty`） | — |

一句话：**注释不丢、缩进不动、只改点名的键；写不了的形状停手并给行号，绝不猜。**

### 7.6 卸载执行面：**没有做**（别照 §2.7 的「真删」去找代码)

M6 只做了**只读预览**（`stack uninstall`）。「知识库永不删用户数据」这条红线在 M6 的落实方式是
**结构上写不出删数据**：`kind=paths` 的组件只允许 `templates` installer，`paths` installer 在加载期就被拒（§2.7），
而 `templates` 只删「与内置模板逐字节一致」的文件。真正的删除执行面留给后面（谁做谁按 §2.7 那条逐字实现）。

### 7.7 agents 接线时的三个文件系统细节（复审后定死）

| 情形 | 行为 | 为什么 |
| --- | --- | --- |
| 配置文件是**符号链接**（stow / chezmoi 管的 dotfiles） | 顺着链接读到**真实目标**，读/备份/写都落在真实目标上；**链接本身保持不动**，输出里注明「软链 → 实际写 <真实路径>」；链接层数上限 16 层，超了停手 | `fsutil.WriteAtomically` 是「临时文件 + rename」，rename 到软链路径会把**软链换成普通文件**，用户仓库里的真文件反而没被改（看起来配好了、其实没生效） |
| 含 key、但**这次不需要写内容**（已是目标值）、权限还是 0644 | **仍然执行 `chmod 0600`**，并在输出与审计里各说一次（审计行带原权限）；`--dry-run` 下只说「真跑时会 chmod」，不改权限 | 契约 §2.6 规则 5 的意图是「含 key 的文件应当是 0600」。只说 `→0600` 却不做，是最容易把明文 key 留在盘上的情形 |
| `json-merge` 写入 | 写完/内容已是目标值时，输出都会说明「JSON 是整文件重写：按库的顺序排键、缩进统一 2 空格，原文在备份里」 | 契约 §2.6 规则 1 要求「输出里要告知这一点」；不说的话用户会以为只有点名的键被碰过 |
