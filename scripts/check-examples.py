#!/usr/bin/env python3
"""样例配置校验：仓库根 config/*.example.json 是唯一真源，daemon 内嵌副本必须与之一致。

不一致通常意味着改了样例忘了 `just sync-assets`——那会让编译进二进制的模板
和仓库里的样例悄悄分叉，别人 --init 出来的配置就跟文档对不上。
"""

from __future__ import annotations

import json
import pathlib
import sys

PAIRS = [
    ("config/config.example.json", "daemon/internal/settings/assets/config.example.json"),
    ("config/links.example.json", "daemon/internal/settings/assets/links.example.json"),
]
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

    if failed:
        return 1
    print("✅ 样例 JSON 合法，且内嵌副本与仓库样例一致")
    return 0


if __name__ == "__main__":
    sys.exit(main())
