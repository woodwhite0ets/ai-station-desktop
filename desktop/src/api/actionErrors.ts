import { ApiError } from './client'
import { explainFailure } from './failures'

/* POST /api/actions/{id}/run 的状态码 → 人话（契约 §11 的判定顺序）。
   界面不显示「HTTP 409」了事：每个码都对应一种可处置的情形，
   处置办法写在 hints 里，daemon 的 detail（为什么、怎么办）原样附在最后。 */

export type ActionFailureKind =
  | 'no-confirm' // 400
  | 'blocked-source' // 403：非本机 / 跨站守卫
  | 'busy' // 409：已有动作在跑，或动作现在不能执行
  | 'content-type' // 415
  | 'unknown-action' // 404：这个 id 不认识
  | 'old-daemon' // 404 且连 /api/doctor 也 404：daemon 版本较旧
  | 'auth' // 401
  | 'network'
  | 'server'
  | 'unknown'

export type ActionFailure = {
  kind: ActionFailureKind
  title: string
  hints: string[]
  /** 原始错误文案：排查时有用，界面小字显示 */
  message: string
}

export function explainActionFailure(
  err: unknown,
  ctx: { daemonOld: boolean; baseUrl?: string },
): ActionFailure {
  const message =
    err instanceof ApiError && err.detail ? `${err.message}（${err.detail}）` : err instanceof Error ? err.message : String(err)

  if (err instanceof ApiError) {
    const detail = err.detail
    const tail = detail ? [`daemon 原话：${detail}`] : []
    switch (err.status) {
      case 400:
        return {
          kind: 'no-confirm',
          title: 'daemon 没收到二次确认，拒绝执行',
          hints: [
            '请求体只能是 {"confirm": true}：界面在确认弹窗里点「确认执行」才会带上它',
            '如果没有确认弹窗就发出了请求，那是界面 bug；刷新页面重来一次',
            ...tail,
          ],
          message,
        }
      case 403:
        return {
          kind: 'blocked-source',
          title: 'daemon 拒绝了这次请求：来源不合法',
          hints: [
            '需要 root 的动作只接受本机来源：请求必须来自 daemon 那台机器的回环地址，且不经过反向代理（有 X-Forwarded-For 这类头一律算远程）',
            '另外跨站守卫要求 Origin 同源或 Sec-Fetch-Site 是 same-origin / none：从别的网页点过来会被挡',
            '到工作站本机（或桌面端）上再点一次；远程浏览器只能看，不能一键改',
            ...tail,
          ],
          message,
        }
      case 404:
        return ctx.daemonOld
          ? {
              kind: 'old-daemon',
              title: 'daemon 版本较旧，没有受控执行接口',
              hints: [
                '这台 daemon 既不认识 /api/actions 也不认识 /api/doctor（都返回 404）：它还没升级到带体检与动作的版本',
                '升级后这一屏才有内容：换上新的 ai-stationd 二进制，再 systemctl restart ai-stationd',
                ...tail,
              ],
              message,
            }
          : {
              kind: 'unknown-action',
              title: 'daemon 不认识这个动作 id',
              hints: [
                '动作 id 只认契约 §11 表格里的那七个常量；界面应该只发目录里列出的 id',
                '如果目录里有、执行时 404，多半是界面版本比 daemon 新：刷新页面让目录重新拉一次',
                ...tail,
              ],
              message,
            }
      case 409:
        return {
          kind: 'busy',
          title: '动作现在不能执行',
          hints: [
            '同一时刻只允许一个动作在跑：等正在跑的那个结束（目录里的 running 会消失）再点',
            '发行版认不出来、进程没有 root 又没装提权规则、缺 systemd 前提、已有单元内容与本次生成冲突，也归到这里',
            '下面的 daemon 原话会说明是哪一种',
            ...tail,
          ],
          message,
        }
      case 415:
        return {
          kind: 'content-type',
          title: '请求体格式被挡下：Content-Type 不是 application/json',
          hints: [
            '跨站页面的简单请求在这一关就被挡住，这正是它存在的意义',
            '界面正常请求都会带 application/json；手工 curl 试的时候加 -H "Content-Type: application/json"',
            ...tail,
          ],
          message,
        }
      case 401:
        return {
          kind: 'auth',
          title: '需要访问令牌',
          hints: ['这台 daemon 开了 token：到「设置」里填上，再回来点一次', ...tail],
          message,
        }
    }
  }

  const guidance = explainFailure(err, {
    baseUrl: ctx.baseUrl ?? '',
    pageProtocol: typeof window === 'undefined' ? undefined : window.location.protocol,
  })
  const kind: ActionFailureKind =
    guidance.kind === 'forbidden'
      ? 'blocked-source'
      : guidance.kind === 'auth'
        ? 'auth'
        : guidance.kind === 'server'
          ? 'server'
          : guidance.kind === 'timeout' || guidance.kind === 'tls' || guidance.kind === 'not-api'
            ? 'network'
            : 'unknown'
  return { kind, title: guidance.title, hints: guidance.hints, message }
}
