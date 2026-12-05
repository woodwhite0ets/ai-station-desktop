/* Tauri 外壳的桥接层：所有原生能力都收在这里，Web 预览时自动降级为浏览器行为。 */

export const isTauri =
  typeof window !== 'undefined' &&
  '__TAURI_INTERNALS__' in (window as unknown as Record<string, unknown>)

/** 用 Rust 侧发请求：绕开 CORS，工作站不需要为桌面端放行任何 Origin。 */
export async function nativeFetch(input: string, init?: RequestInit): Promise<Response> {
  const { fetch } = await import('@tauri-apps/plugin-http')
  return fetch(input, init as Parameters<typeof fetch>[1])
}

export async function openExternalUrl(url: string): Promise<void> {
  if (isTauri) {
    const { openUrl } = await import('@tauri-apps/plugin-opener')
    await openUrl(url)
    return
  }
  window.open(url, '_blank', 'noopener,noreferrer')
}

/** 桌面通知：Web 模式下静默跳过。 */
export async function notify(title: string, body: string): Promise<void> {
  if (!isTauri) return
  try {
    const { isPermissionGranted, requestPermission, sendNotification } = await import(
      '@tauri-apps/plugin-notification'
    )
    let granted = await isPermissionGranted()
    if (!granted) granted = (await requestPermission()) === 'granted'
    if (granted) sendNotification({ title, body })
  } catch {
    /* 通知失败不影响主流程 */
  }
}

export async function setAutostart(enabled: boolean): Promise<boolean> {
  if (!isTauri) return false
  const { enable, disable, isEnabled } = await import('@tauri-apps/plugin-autostart')
  if (enabled) await enable()
  else await disable()
  return isEnabled()
}

export async function getAutostart(): Promise<boolean> {
  if (!isTauri) return false
  const { isEnabled } = await import('@tauri-apps/plugin-autostart')
  return isEnabled()
}
