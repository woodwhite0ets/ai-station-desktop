import { isTauri } from './tauri'
import type { ToolInfo } from '../api/types'

/* 本机（Windows）的 AI 工具扫描：调用 Tauri 命令，Rust 侧用固定 allowlist 探测。
   浏览器预览没有这个能力，返回 null，界面显示「仅安装版可用」。 */

export async function scanLocalTools(force = false): Promise<ToolInfo[] | null> {
  if (!isTauri) return null
  try {
    const { invoke } = await import('@tauri-apps/api/core')
    return await invoke<ToolInfo[]>('scan_tools', { force })
  } catch {
    return null
  }
}
