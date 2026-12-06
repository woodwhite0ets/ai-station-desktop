# 装配契约（STACK-CONTRACT）

> 状态：**M5 已落地（只读）**。`plan` / `status` 已经能跑；`apply`（真的装）是 M6，
> 本文件里凡是标 **M6** 的都还没实现，写在这里是为了先把形状定死。

## 0. 这个契约解决什么

AI Station 现在的边界是「只读观测 + 白名单动作」：装完只得到一块仪表盘，
**工作流本身还得用户自己搭**。装配层要补的就是这一段：

```
选档位 → 出计划（plan）→ 如实报现状（status）→ M6：受控执行 → 自动登记进服务清单 → 自检证明能用
```

目标一句话：**让一个陌生人在一台干净的 Linux 上，从「什么都没有」到「Orca 能连、模型能答、
知识库能查」**，中途不需要自己拼一串组件的安装命令。

非目标（明确不做）：

- 不做通用配置管理（不当 Ansible / Nix）；一次装好即可，后续升级交给各组件官方渠道。
- 不做容器编排（不引入 k8s / compose 栈）；docker 只用来跑单容器组件。
- 不接管用户已有的服务；配方只看「有没有、活没活」，不改造别人装好的东西。
- 不做任意命令执行——见第 4 节的硬边界。

## 1. 默认档位：`orca`

产品默认档是 `recipes/stacks/orca.json`（`--stack orca`，也是不传参数时的默认）。
三件套一条线：**工作台 + 模型网关 + 知识库**，再加本产品自己的控制面。

| # | 组件 | 角色 | 形态 | 端口 | 从哪装 |
| --- | --- | --- | --- | --- | --- |
| 1 | `ai-stationd` | 必需 | system | 7777 | 本控制面：GitHub Release 静态二进制 |
| 2 | `orca` | 必需 | user | 6768 | 工作台 host：`stablyai/orca` 的 `orca-server-linux-{arch}.tar.gz`（带 sha256） |
| 3 | `magpie` | 必需 | user | 3430 | 模型网关：`yetone/magpie` 的 `magpie-cli-linux-{arch}` 静态二进制（带 sha256） |
| 4 | `openviking` | 必需 | user | 1933 | 知识库：`uv tool install openviking` |

**一句实话**：默认档四件**全部可以从公开渠道自动装配**：控制面与本产品（GitHub Release 的
`ai-stationd` 静态二进制）、Orca 工作台（`stablyai/orca` 的 server tarball）、Magpie 网关
（`yetone/magpie` 的 linux 二进制）、知识库（`uv tool install openviking`）。没有「只能人工」的组件。

两处资产选择是实测定的，不是照名字猜的：magpie 取 `magpie-cli-linux-{arch}`（静态 Go，空容器里直接能跑、`magpie web --gateway` 就是无桌面网关），不是 GUI 版 `magpie-linux-{arch}`（实测缺 wayland/glib 起不来）；orca 取 server-only 的 `orca-server-linux-{arch}.tar.gz`，不带桌面端那套 .deb/.AppImage。

**想在本机跑模型**不是默认路径：那要 `--stack models`（Ollama / Qdrant / LiteLLM / Open WebUI），
需要 GPU 或够用的内存。其余两个加项档：`expose`（Caddy 反代 + HTTPS）、`backup`（restic）。
`minimal` 档只有 `ai-stationd`（先把仪表盘跑通）。

档位一览：

| 档位 | 组件 | 什么时候用 |
| --- | --- | --- |
| `orca`（默认） | ai-stationd / orca / magpie / openviking | 正常工作台：三件套 + 控制面 |
| `minimal` | ai-stationd | 先把仪表盘跑通 |
| `models` | ollama / qdrant / litellm / open-webui | 要在本机跑模型、有 GPU 或够用的内存 |
| `expose` | caddy | 要从别的机器或公网访问 |
| `backup` | restic | 数据比机器贵，要加密备份 |

**用户搭配其他项目**：把配方文件放进自己的目录，用 `--recipes <dir>` 或环境变量
`AI_STATION_RECIPES=<dir>` 追加；同 `id` 覆盖内置，`<dir>/stacks/*.json` 追加档位。
配方是数据不是代码——用户能加组件，但加不出新的执行能力（第 4 节）。

## 2. 数据模型

### 2.1 组件配方 `recipes/<id>.json`

```json
{
  "schemaVersion": 1,
  "id": "qdrant",
  "title": "向量库（Qdrant）",
  "kind": "docker",                 // system | user | docker | binary
  "desc": "文档与会议记录的检索底座",
  "requiresRoot": true,
  "sizeMB": 300,                    // 只算二进制，不含模型权重与数据
  "ports": [6333],
  "dependsOn": [],                  // 先装谁；走拓扑排序，成环直接拒绝
  "detect": { "container": "qdrant", "port": 6333 },
  "install": [ { "installer": "docker-image", "image": "qdrant/qdrant", "container": "qdrant", "ports": ["6333:6333"], "volumes": ["qdrant-storage:/qdrant/storage"], "restart": "unless-stopped" } ],
  "verify": [ { "kind": "tcp", "port": 6333 }, { "kind": "http", "url": "http://127.0.0.1:6333/healthz", "expectStatus": 200 } ],
  "uninstall": { "installer": "docker-image", "container": "qdrant", "volumes": ["qdrant-storage"] }
}
```

`schemaVersion` 不认的版本**直接拒绝**，不猜、不降级解析。

### 2.2 `detect`：怎么判断它已经在本机（至少给一条）

| 字段 | 含义 | 判定 |
| --- | --- | --- |
| `binary` | PATH 里的可执行名 | 找到 = 在位；`versionArgs` 给了就顺手取版本 |
| `binaries` | 额外候选（PATH 名或路径，路径可写 `~`） | 依次尝试，任一命中 = 在位；`~/…` 按 `HOME` 展开；正路径按「存在」判（不要求可执行位，2 KB 的启动器也算） |
| `unit` + `unitScope` | unit 名；`system`（默认）/ `user` | `systemctl [--user] is-active` = `active` 才算在位 |
| `container` | docker 容器名 | `docker inspect -f {{.State.Running}}` = `true` |
| `port` | 回环端口 | **只作证据，不作「已装」判据**（可能是别的进程） |

**PATH 决定结果 —— 这是个真坑**：裸名字（`binary` / `binaries` 里不带 `/` 的项）只能靠
daemon **进程自己的** PATH 找。把 `~/.local/bin` 从 PATH 去掉，同一台装好的机器就会从 4/4 掉到 2/4；
而 `scripts/bootstrap.sh` 生成的 unit 是 `User=root` 且**不带 `Environment=PATH`**，优先级比
`packaging/ai-stationd.service` 低。所以：

> 配方只要知道「东西装在哪」，就应该同时给**绝对路径候选**（支持 `~`），裸名字只当兜底。
> 例：`magpie` 给 `~/.local/bin/magpie` 与 `~/.local/libexec/magpie`；`openviking` 给
> `~/.local/bin/ov` 与 uv tool 的 bin 目录；`orca` 给 `/opt/Orca/resources/bin/orca-ide`。

证据文案也分开：裸名字缺说「二进制 x 不在 PATH」，路径缺说「路径 x 不存在」——
对路径说「不在 PATH」会把人引到错的排查方向。

本机没有 systemd / docker 时，对应判据**如实说「跳过」**，不假装「未安装」——
这与 `docs/API-CONTRACT.md` §10 的 `skip` 语义一致。

### 2.3 `install` / `uninstall`：installer 枚举（v1 只有七种）

| `installer` | 必填字段 | 说明 |
| --- | --- | --- |
| `package` | `apt` / `dnf` / `pacman` 至少一个 | 走发行版包管理器；缺该发行版的包名就报「本发行版无此包」 |
| `release-binary` | `repo`、`asset`（含 `{arch}`）、`archMap`（必须覆盖 amd64/arm64）、`format`、`extractTo` 或 `link`；可选 `sha256Asset` | 从 GitHub Release 取。**下载必须带超时 / 重试 / `file://` 兜底**（v0.6.3 的口径），不许再出现静默挂住 |
| `docker-image` | `image`、`container`（安装时两者都要；卸载只要 `container`）；可选 `ports` / `volumes` / `restart` | 单容器组件。没有 docker = 前提缺失，**不去替用户装 docker** |
| `uv-tool` | `package` | 执行 `uv tool install <package>`（卸载是 `uv tool uninstall <package>`）。前提是本机已有 `uv`；没有 = 前提缺失，**不去替用户装 uv** |
| `npm-global` | `package` | 执行 `npm i -g <package>`（卸载是 `npm rm -g <package>`）。前提是 `npm` 在 PATH 上；没有 = 前提缺失，**不去替用户装 node** |
| `paths` | `paths` | 只用于卸载：删这些路径 |
| `manual` | `doc` 或 `why` | 上游没有无人值守方式时如实标「人工」，plan 里单独计数，M6 不执行。两个都给时**都会出现**：`doc` 说去哪装，`why` 说为什么人工 / 装完怎么起（例：orca 的 `orca-ide serve --port 6768`），不许一个盖掉另一个 |

`uv-tool` 与 `npm-global` 都只吃结构化包名，**不带 shell**：没有 `sh -c`，包名不拼接、不经过 shell 解释。
包名形状在**加载时**就卡住（它会进日志、计划、界面，M6 还要拿它构造 argv）：
`^@?[A-Za-z0-9][A-Za-z0-9._@/-]*$`（允许一个前导 `@` 以支持 npm 的 `@scope/name`），
长度上限 128；带空格、`;`、`|`、`$`、反引号、换行或超长的包名直接让该配方加载失败并给出原因，
**不静默跳过**。这条规则与「不带 shell」是配套的，不是可选项。

`format` 只能是 `bin` / `tar.gz` / `tar.zst` / `tar.xz`。`{arch}` 按 `archMap` 映射
（Orca 用 `x64`、Ollama 用 `amd64`、Qdrant 用 `x86_64` —— 各家命名不统一，映射写在配方里）。

`release-binary` 的三条细则（都是实测出来的，不是约定俗成）：

- **`~` 会展开**：`extractTo` / `link` / `uninstall.paths` 里的 `~/…` 按**安装目标用户**的 HOME 展开。
  例：orca 装到 `~/.local/opt/orca` + `~/.local/bin/orca-ide`；magpie 只给 `link: ~/.local/bin/magpie`。
- **tarball 的唯一顶层目录要剥掉**：`orca-server-linux-{arch}.tar.gz` 里只有一个
  `orca-server-<版本>-linux-<arch>/`，里面才是 `bin/orca-ide`、`orcad/`、`runtimes/`。含版本号的顶层目录不能进 `link`
  （一升级就断），所以执行器解 tar 时要 `--strip-components=1`，解到 `extractTo`（例：`~/.local/opt/orca/bin/orca-ide`）。
  `link` 写解包后**可执行文件的绝对路径**（放在 PATH 上）；包内相对路径（例：`bin/orca-ide`）写进 `notes`。
- **`sha256Asset` 是校验和文件名**，文件里那一行的文件名必须与 `asset` 对得上（orca：`orca-server-sha256sums.txt`；
  magpie：`SHA256SUMS`）。上游没提供校验和就留空，并在 `notes` 里写「上游未提供校验和」——不能假装有。

### 2.4 `verify`：装配完成的定义

**「命令返回 0」不算完成，验收过了才算。** 判据三种：

- `{"kind":"tcp","port":N}` — 回环端口可连（**最弱的一条**：只证明「有人占着这个端口」）；
- `{"kind":"http","url":"…","expectStatus":200,"bodyContains":"\"ok\":true"}` — 状态码对**且**响应体含指定片段（`bodyContains` 用来挡「404 页 / 静态站 / 别人的服务冒充」）；
- `{"kind":"command","argv":["restic","version"],"expectExit":0}` — 跑一条固定 argv（不走 shell）。

判据强度：**能用 `http` + `bodyContains` 就不要只用 `tcp`**。默认档里的实证：`openviking`
`GET /health` → 200 且含 `"healthy":true`；`orca` `GET /` → 200 且含 `Orca Web`。`tcp` 留作次要判据。

**来源决定能不能用 `command`**：只有**内置配方**能带 `command`；用户目录（`--recipes` /
`AI_STATION_RECIPES` / HTTP 的 `?recipes=`）里的配方写它 → 加载被拒并指出是哪份文件的第几条判据。
细则（含「覆盖不继承来源戳」与执行阶段闸门）见 §4 第 1 条。

### 2.5 档位 `recipes/stacks/<id>.json`

```json
{ "schemaVersion": 1, "id": "orca", "title": "以 Orca 为工作台（默认档）", "desc": "…",
  "components": [ { "id": "ai-stationd", "role": "required" }, { "id": "orca", "role": "required" }, … ] }
```

`role` 只能是 `required` / `recommended` / `optional`。**顺序即人的意图**：依赖总排在
依赖者之前，同层按档位里的书写顺序；档位没写但被 `dependsOn` 引用的组件会被补进计划，
角色标 `dependency`。

## 3. CLI（M5 已实现，只读）

```sh
ai-stationd stack list                     # 可用档位（--json 的字段与 GET /api/stack 的 availableStacks 同一份：id/title/desc/isDefault，见 docs/API-CONTRACT.md §13）
ai-stationd stack plan  [--stack orca] [--recipes DIR] [--json]
ai-stationd stack status [--stack orca] [--recipes DIR] [--json]
```

- `plan`：打印有序步骤、安装方式、端口、体积、依赖、验收判据、备注；`--json` 给结构化同一份数据。
- `status`：逐组件探测并列出证据（二进制路径 / unit 状态 / 容器状态 / 端口应答 / 版本）。
  退出码：`0` = 必需组件都在位；`1` = 有必需组件缺失或参数/配方错误；`2` = 用法错误。
- 本版**没有 `apply`**：`ai-stationd stack apply` 直接返回用法错误（2），免得有人以为已经能一键装。
- 同一份数据的 HTTP 面（桌面端「装配」页用）：`GET /api/stack` 与 `GET /api/stack/status`，
  形状见 `docs/API-CONTRACT.md` §13；`status` 在 HTTP 面有 10 秒缓存，`plan` 不缓存。
  两个端点都只读，与 CLI 共用 `BuildPlan` / `recipeStatus` / `Verify`，不另算一遍。

## 4. 安全边界（不可协商）

1. **配方里没有任何 shell 字符串**。installer 是枚举，参数是结构化字段（形状也有白名单：包名见 §2.3）。

   **执行能力的边界由「配方来自哪里」决定**（这是上面那句「不能扩出新的执行能力」的准确表述）：

   - **内置 `recipes/`**（`//go:embed` 进二进制，随发版分发，等价于代码）：允许 `verify.kind=command`，跑的是配方里写死的 argv。
   - **用户目录**（`--recipes <dir>` / `AI_STATION_RECIPES`，也能由 HTTP 的 `?recipes=` 指定；只做追加与同 `id` 覆盖）：**只能是数据**，不允许 `verify.kind=command`。命中就整份拒绝并说明是哪份文件的第几条判据（`400`，不静默降级）；执行阶段还有一道闸门，即使绕过加载也不会跑用户定义的 argv，`status` 里那条判据显示为不通过并注明「用户配方不允许 command 判据」。
   - 用户配方同 `id` 覆盖内置时**不继承**内置的来源戳：覆盖成用户配方就失去 command 资格（自己签发执行能力这条路是封死的）。
   - 因此「配方目录」是运维信任边界：谁能让 daemon 读某个目录，谁就决定了它会执行哪些**内置** argv；用户目录本身永远只贡献数据。
2. **执行面（M6）也不走 shell**：`exec.CommandContext(argv...)`，没有 `sh -c`，不拼接。
3. **root 只按需拿**：`requiresRoot` 的组件由一次性提权会话执行（`sudo` 一条固定命令），
   daemon 自身仍按 `packaging/ai-stationd.service` 里的最小 caps 运行，不常驻 root。
4. **凭据不落配方、不落日志**：网关 key、restic 密码这类只进 `config.json`（0600）或独立配置文件，
   plan / status / 审计日志里一律打码。
5. **只动自己装的东西**：`uninstall` 只删配方里写明的路径/容器/包；不猜、不递归删。
6. **幂等 + 可续跑**：每步先 `detect`，在位就跳过并打印「已在位」；失败非零退出，重跑从断点继续。

## 5. 与既有契约的关系

- 装配完成后把组件写进服务清单（`servicesPath` 指向的 JSON，字段见 `docs/API-CONTRACT.md` §9），
  于是总览页 / 服务矩阵 / 日志 / 白名单重启**立刻可用**——装配不是另起一套，是给观测层喂数据。
- 装配的成功判据与 `GET /api/selftest`（§5）同源：例如「知识库真能查到」这类用例，
  从「用户自己配 selftestBin」变成「装完自动带上」。
- 参考清单 `config/stacks/stack-*.json`（观测用）与 `recipes/`（安装用）**是两件事**：
  前者说「该有哪些服务」，后者说「怎么把它装出来」。M6 落地时由 recipe 生成前者。

## 6. 里程碑

| 阶段 | 内容 | 验收 |
| --- | --- | --- |
| **M5（已完成）** | 本文件 + `recipes/` + `stack list/plan/status` | 干净机器上 `plan` 出 4 步（ai-stationd → orca → magpie → openviking）、`status` 如实报未安装；`go test ./...` 绿 |
| **M6** | `apply`：受控执行器逐 step 幂等安装、超时重试、日志落 `~/.local/state/ai-station/`、失败非零 | 干净 `ubuntu:24.04` 容器里从零装到 `status` 全 ✓ 且 `verify` 全过 |
| **M7** | 桌面端「装配」页：选档 → plan 预览 → 复制那条 sudo 命令 → 回来刷状态 | 界面能跑完一次真实装配 |

M6 / M7 的具体参数不在本文件里写死：`apply` 的 CLI 形状、日志位置、审计字段，等 M6 提案时再定。

### M6 待定项（现在只记录，不实现）

1. **`service` 块**：配方现在只描述「怎么装」，没有描述「怎么让它作为服务跑起来」——
   `orca-serve` / `magpie` / `openviking` 在本机都是 systemd **user** unit。M6 需定义
   `{ unit, exec, args, env, enable }`，由 `apply` 生成 `~/.config/systemd/user/<unit>.service`
   并 `systemctl --user enable --now`。没有这一块，「装好了」和「跑起来了」是两件事。
2. **`uv` / `npm` 前提检查**：`uv-tool` / `npm-global` 现在只有文档承诺「前提缺失就报缺失」，
   M6 要先探测 `uv` / `npm` 再执行，且**不替用户装**它们。
3. **卸载动词映射**：`uv tool uninstall` / `npm rm -g` 只在文档里，M6 的 `DescribeUninstall` 要跟着落地。
