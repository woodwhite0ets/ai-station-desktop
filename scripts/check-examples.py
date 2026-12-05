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

    if failed:
        return 1
    print("✅ 样例 JSON 合法，且内嵌副本与仓库样例一致")
    return 0


if __name__ == "__main__":
    sys.exit(main())
