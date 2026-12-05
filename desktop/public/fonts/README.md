# 自托管字体

| 文件 | 字体 | 许可 | 用途 |
|---|---|---|---|
| `jetbrains-mono-400.woff2` | [JetBrains Mono](https://github.com/JetBrains/JetBrainsMono) Regular | SIL Open Font License 1.1 | 端口 / 延迟 / ID / 计数等元数据 |
| `jetbrains-mono-700.woff2` | JetBrains Mono Bold | SIL Open Font License 1.1 | 同上的强调态 |

两个文件都是 Latin 子集（各约 21 KB），中文元数据由系统字体回退。
正文字体不打包：衬线标题走系统 `Noto Serif CJK SC` → 宋体，避免安装包被字体撑大。
