#!/usr/bin/env python3
"""样例配置校验：仓库根 config/*.example.json 是唯一真源，daemon 内嵌副本必须与之一致。

不一致通常意味着改了样例忘了 `just sync-assets`——那会让编译进二进制的模板
和仓库里的样例悄悄分叉，别人 --init 出来的配置就跟文档对不上。
"""

from __future__ import annotations

import json
import pathlib
import re
import sys

PAIRS = [
    ("config/config.example.json", "daemon/internal/settings/assets/config.example.json"),
    ("config/links.example.json", "daemon/internal/settings/assets/links.example.json"),
]
# 装配配方：仓库根 recipes/ 是真源，daemon 内嵌副本必须一致（否则 --stack plan 与文档分叉）
RECIPE_FILES = [
    "recipes/ai-stationd.json",
    "recipes/kb.json",
    "recipes/kb-memos.json",
    "recipes/kb-silverbullet.json",
    "recipes/magpie.json",
    "recipes/orca.json",
    "recipes/stacks/minimal.json",
    "recipes/stacks/orca.json",
]
# agent 配置：同样是「数据不是代码」，仓库根 agents/ 是真源，内嵌副本必须一致
AGENT_FILES = [
    "agents/aider.json",
    "agents/claude.json",
    "agents/codex.json",
    "agents/gemini.json",
    "agents/opencode.json",
    "agents/qwen.json",
]
INSTALLERS = ("package", "release-binary", "docker-image", "paths", "manual")
# 只用于卸载的安装器：删「我们放进去的模板文件」，目录永不删（kind=paths 的知识库专用）
UNINSTALL_ONLY_INSTALLERS = ("templates",)
ARG_PLACEHOLDERS = ("@LAN_ADDRESS@",)
# 仓库根 templates/ 是模板真源，daemon 内嵌副本必须一致（打包后的二进制从这里取）
TEMPLATE_FILES = ["templates/kb/README.md"]
KINDS = ("system", "user", "docker", "binary", "paths")
SERVICE_MANAGERS = ("systemd-user", "systemd-system", "none")
MERGE_FORMATS = ("json-merge", "toml-merge", "yaml-merge", "env-append")
# 只允许这两种网关占位符：多一种就等于多一条「从别处取值写进用户配置文件」的路径
PLACEHOLDERS = ("{{gateway.baseUrl}}", "{{gateway.key}}")
# service.args 里不许出现的字符（args 是分开的 argv，不经 shell，这些没有正当用途）
FORBIDDEN_ARG_CHARS = set(" \t\n\r;&|$`<>(){}\\\"'*?!")
KEY_RE = re.compile(r"^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$")
UNIT_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9@._-]{0,63}$")
PLACEHOLDER_RE = re.compile(r"\{\{[^{}]*\}\}")

JSON_FILES = [
    "config/config.example.json",
    "config/links.example.json",
    "config/services.example.json",
    "config/stacks/stack-minimal.json",
    "config/stacks/stack-agent.json",
    "config/stacks/stack-orca.json",
    "config/stacks/stack-team.json",
]


def main() -> int:
    root = pathlib.Path(__file__).resolve().parent.parent
    failed = False

    for rel in JSON_FILES:
        path = root / rel
        if not path.exists():
            print(f"❌ 缺文件：{rel}")
            failed = True
            continue
        try:
            json.loads(path.read_text(encoding="utf-8"))
        except json.JSONDecodeError as exc:
            print(f"❌ {rel} 不是合法 JSON：{exc}")
            failed = True

    for src, dst in PAIRS:
        a, b = root / src, root / dst
        if not a.exists() or not b.exists():
            print(f"❌ 缺文件：{src} / {dst}")
            failed = True
            continue
        if a.read_bytes() != b.read_bytes():
            print(f"❌ 内嵌样例与仓库样例不一致：{src} ≠ {dst}\n   跑 `just sync-assets` 后再提交")
            failed = True

    # 参考清单的契约字段自检：id/kind/unit/desc 必须齐，ports 必须是数字或 {port}，
    # probe 只能是 http / tcp（cmd 之类的执行型探针在契约层就不存在）
    for rel in JSON_FILES:
        if "/stacks/" not in rel and not rel.endswith("services.example.json"):
            continue
        data = json.loads((root / rel).read_text(encoding="utf-8"))
        for item in data.get("services", []):
            for key in ("id", "kind", "unit", "desc"):
                if not item.get(key):
                    print(f"❌ {rel}: 条目缺 {key}: {item}")
                    failed = True
            if item.get("kind") not in ("system", "user", "docker", "cmd"):
                print(f"❌ {rel}: kind 非法 {item.get('kind')!r}（{item.get('id')}）")
                failed = True
            for port in item.get("ports", []):
                if not isinstance(port, (int, dict)):
                    print(f"❌ {rel}: ports 元素非法 {port!r}（{item.get('id')}）")
                    failed = True
            probe = item.get("probe")
            if probe is not None:
                if probe.get("type") not in ("http", "tcp"):
                    print(f"❌ {rel}: probe.type 只能是 http / tcp，实际 {probe.get('type')!r}（{item.get('id')}）")
                    failed = True

    # 配方自检：真源里每份都要能解析，且内嵌副本一字不差（daemon 读的是内嵌那份）
    for rel in RECIPE_FILES:
        path = root / rel
        if not path.exists():
            print(f"❌ 缺配方：{rel}")
            failed = True
            continue
        try:
            data = json.loads(path.read_text(encoding="utf-8"))
        except json.JSONDecodeError as exc:
            print(f"❌ {rel} 不是合法 JSON：{exc}")
            failed = True
            continue
        embedded = root / "daemon/internal/stack/assets" / rel
        if not embedded.exists():
            print(f"❌ 缺内嵌副本：{embedded.relative_to(root)}（跑 `just sync-recipes`）")
            failed = True
        elif embedded.read_bytes() != path.read_bytes():
            print(f"❌ 内嵌配方与仓库配方不一致：{rel}\n   跑 `just sync-recipes` 后再提交")
            failed = True
        if "/stacks/" in rel:
            continue
        for i, step in enumerate(data.get("install", []) or []):
            if step.get("installer") not in INSTALLERS:
                print(f"❌ {rel}: install[{i}].installer 非法 {step.get('installer')!r}（只能是 {'/'.join(INSTALLERS)}）")
                failed = True
        uninstall = data.get("uninstall")
        uninstall_steps = uninstall if isinstance(uninstall, list) else ([uninstall] if uninstall else [])
        for step in uninstall_steps:
            inst = step.get("installer")
            if inst not in INSTALLERS + UNINSTALL_ONLY_INSTALLERS:
                print(f"❌ {rel}: uninstall.installer 非法 {inst!r}")
                failed = True
            if inst in UNINSTALL_ONLY_INSTALLERS and not (step.get("files") or []):
                print(f"❌ {rel}: {inst} 卸载必须列出我们放进去的 files")
                failed = True
            for f in step.get("files", []) or []:
                if "/" in f or "\\" in f or f in (".", ".."):
                    print(f"❌ {rel}: uninstall.files 只能是文件名（不许目录或 ..）：{f!r}")
                    failed = True
        # 数据安全：kind=paths 的组件卸载只能用 templates，且不许把目录当删除目标
        if data.get("kind") == "paths" and data.get("uninstall"):
            if (data.get("uninstall") or {}).get("installer") != "templates":
                print(f"❌ {rel}: kind=paths 的组件卸载只能用 templates（否则会删用户笔记）")
                failed = True
        for i, tpl in enumerate(data.get("templates", []) or []):
            src = tpl.get("from", "")
            if not (root / "templates" / src).exists():
                print(f"❌ {rel}: templates[{i}].from 指向不存在的模板 templates/{src}")
                failed = True
            to = tpl.get("to", "")
            if "/" in to or "\\" in to or to in ("", ".", ".."):
                print(f"❌ {rel}: templates[{i}].to 只能是文件名：{to!r}")
                failed = True
        if not data.get("verify"):
            print(f"❌ {rel}: 没有验收判据（verify）")
            failed = True
        if not data.get("detect"):
            print(f"❌ {rel}: 没有探测判据（detect）")
            failed = True

    # 内嵌副本不能有残留：cp 不会删除已经删掉的配方，留着就是二进制里多一份幽灵配方
    for src_dir, dst_dir in (("recipes", "daemon/internal/stack/assets/recipes"), ("agents", "daemon/internal/agents/assets")):
        src = root / src_dir
        dst = root / dst_dir
        src_names = {p.name for p in src.glob("*.json")}
        dst_names = {p.name for p in dst.glob("*.json")} if dst.exists() else set()
        for extra in sorted(dst_names - src_names):
            print(f"❌ 内嵌副本有残留：{dst_dir}/{extra}（真源里已经没有它了，删掉再提交）")
            failed = True
        for missing in sorted(src_names - dst_names):
            print(f"❌ 缺内嵌副本：{dst_dir}/{missing}（跑 `just sync-recipes`）")
            failed = True

    # 组件配方的形状自检：service 块与目录形态判据已经在 daemon 里做了强校验，
    # 这里只挡最容易在评审里漏掉的那几条（枚举、绝对路径、shell 元字符）。
    service_required = {"orca", "magpie"}
    for rel in RECIPE_FILES:
        if "/stacks/" in rel:
            continue
        data = json.loads((root / rel).read_text(encoding="utf-8"))
        rid = data.get("id")
        if data.get("kind") not in KINDS:
            print(f"❌ {rel}: kind 非法 {data.get('kind')!r}（只能是 {'/'.join(KINDS)}）")
            failed = True
        svc = data.get("service")
        if rid in service_required and not svc:
            print(f"❌ {rel}: {rid} 必须写 service 块（装完要真在跑）")
            failed = True
        if not svc:
            continue
        manager = svc.get("manager")
        if manager not in SERVICE_MANAGERS:
            print(f"❌ {rel}: service.manager 非法 {manager!r}（只能是 {'/'.join(SERVICE_MANAGERS)}）")
            failed = True
            continue
        if manager == "none":
            continue
        unit = svc.get("unit", "")
        if not UNIT_RE.match(unit):
            print(f"❌ {rel}: service.unit 非法 {unit!r}（不带路径、不带空格）")
            failed = True
        exe = svc.get("exec", "")
        if not (exe.startswith("/") or exe.startswith("~/")):
            print(f"❌ {rel}: service.exec 必须是绝对路径或以 ~/ 开头，不许裸命令名，实际 {exe!r}")
            failed = True
        for j, arg in enumerate(svc.get("args", []) or []):
            if any(ch in FORBIDDEN_ARG_CHARS for ch in arg):
                print(f"❌ {rel}: service.args[{j}] 含 shell 元字符或空白：{arg!r}")
                failed = True
            for ph in re.findall(r"@[A-Z_]+@", arg):
                if ph not in ARG_PLACEHOLDERS:
                    print(f"❌ {rel}: service.args[{j}] 用了不允许的占位符 {ph!r}（只允许 {ARG_PLACEHOLDERS}）")
                    failed = True
        if not (svc.get("env") or {}).get("PATH"):
            print(f"❌ {rel}: service.env.PATH 必须显式写出（user unit 不继承登录 shell 的 PATH）")
            failed = True

    # agent 配置自检：格式枚举、路径、点号键、占位符白名单、id 唯一
    agent_ids = set()
    for rel in AGENT_FILES:
        path = root / rel
        data = json.loads(path.read_text(encoding="utf-8"))
        embedded = root / "daemon/internal/agents/assets" / path.name
        if not embedded.exists():
            print(f"❌ 缺内嵌副本：{embedded.relative_to(root)}（跑 `just sync-recipes`）")
            failed = True
        elif embedded.read_bytes() != path.read_bytes():
            print(f"❌ 内嵌 agent 配置与仓库真源不一致：{rel}\n   跑 `just sync-recipes` 后再提交")
            failed = True
        aid = data.get("id")
        if aid in agent_ids:
            print(f"❌ agents: id 重复 {aid!r}")
            failed = True
        agent_ids.add(aid)
        configure = data.get("configure") or {}
        if configure.get("format") not in MERGE_FORMATS:
            print(f"❌ {rel}: configure.format 非法 {configure.get('format')!r}")
            failed = True
        cpath = configure.get("path", "")
        if not (cpath.startswith("/") or cpath.startswith("~/")):
            print(f"❌ {rel}: configure.path 必须是绝对路径或以 ~/ 开头，实际 {cpath!r}")
            failed = True
        for key, value in (configure.get("set") or {}).items():
            if not KEY_RE.match(key):
                print(f"❌ {rel}: configure.set 的键不是合法点号路径：{key!r}")
                failed = True
            for ph in PLACEHOLDER_RE.findall(value):
                if ph not in PLACEHOLDERS:
                    print(f"❌ {rel}: configure.set[{key}] 用了不允许的占位符 {ph!r}")
                    failed = True
            if "{{" in PLACEHOLDER_RE.sub("", value) or "}}" in PLACEHOLDER_RE.sub("", value):
                print(f"❌ {rel}: configure.set[{key}] 占位符没写完整：{value!r}")
                failed = True
        if not (configure.get("set") or {}):
            print(f"❌ {rel}: configure.set 不能为空")
            failed = True

    # 模板：仓库 templates/ 是真源，内嵌副本必须一字不差（打包后二进制只认内嵌那份）
    for rel in TEMPLATE_FILES:
        src = root / rel
        embedded = root / "daemon/internal/stack/assets" / rel
        if not src.exists():
            print(f"❌ 缺模板：{rel}")
            failed = True
        elif not embedded.exists():
            print(f"❌ 缺内嵌模板：{embedded.relative_to(root)}（跑 `just sync-recipes`）")
            failed = True
        elif src.read_bytes() != embedded.read_bytes():
            print(f"❌ 内嵌模板与仓库模板不一致：{rel}\n   跑 `just sync-recipes` 后再提交")
            failed = True

    if failed:
        return 1
    print("✅ 样例、配方与 agent 配置合法，内嵌副本与仓库真源一致")
    return 0


if __name__ == "__main__":
    sys.exit(main())
