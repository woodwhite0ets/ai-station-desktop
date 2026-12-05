import { useEffect, useState } from 'react'
import { createRasterScene } from './raster'

/* ============================================================
   开机动画（对齐木白官网首屏）
   ------------------------------------------------------------
   1. 自上而下的噪声扫描把像素企业标「解析」出来（0.9s）；
   2. 之后对角线扫光持续提亮，星点底缓慢闪烁；
   3. 结束后整层淡出，露出应用本体（不是瞬间消失）。
   点击 / 任意键 / Esc 可跳过；prefers-reduced-motion 只画终态静帧。
   ============================================================ */

const HOLD_MS = 2300
const FADE_MS = 420

export function BootScreen({ onDone }: { onDone: () => void }) {
  const [leaving, setLeaving] = useState(false)
  const [progress, setProgress] = useState(0)

  useEffect(() => {
    const canvas = document.getElementById('boot-canvas') as HTMLCanvasElement | null
    if (!canvas) return
    const scene = createRasterScene(canvas)
    const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches

    if (reduced) scene.drawStill()
    else scene.start()

    let finished = false
    const finish = () => {
      if (finished) return
      finished = true
      setLeaving(true)
      window.setTimeout(onDone, reduced ? 0 : FADE_MS)
    }

    const tick = window.setInterval(() => setProgress(scene.revealProgress()), 80)
    const hold = window.setTimeout(finish, reduced ? 700 : HOLD_MS)
    const onResize = () => scene.resize()
    const onSkip = () => {
      scene.drawStill()
      finish()
    }

    window.addEventListener('resize', onResize)
    window.addEventListener('keydown', onSkip)
    window.addEventListener('pointerdown', onSkip)

    return () => {
      finished = true
      scene.stop()
      window.clearInterval(tick)
      window.clearTimeout(hold)
      window.removeEventListener('resize', onResize)
      window.removeEventListener('keydown', onSkip)
      window.removeEventListener('pointerdown', onSkip)
    }
  }, [onDone])

  return (
    <div
      className={`fixed inset-0 z-50 bg-ground transition-opacity duration-[420ms] ${
        leaving ? 'pointer-events-none opacity-0' : 'opacity-100'
      }`}
      aria-label="正在启动 AI Station Desktop"
      aria-busy={!leaving}
    >
      <canvas id="boot-canvas" className="absolute inset-0" />

      {/* 标下说明：mono 大写 kicker + 300 字重衬线一行，与官网首屏同一顺序 */}
      <div className="absolute inset-x-0 flex flex-col items-center gap-3 px-6"
        style={{ top: 'calc(50% + min(27vh, 196px))' }}>
        <p className="mono text-[10.5px] tracking-[0.5em] text-muted">AI STATION · DESKTOP</p>
        <p
          className="font-serif text-[15px] font-light tracking-[0.06em] text-faint transition-opacity duration-500"
          style={{ opacity: progress > 0.55 ? 1 : 0 }}
        >
          初始化工作站
        </p>
        <div className="mt-1 h-px w-44 overflow-hidden bg-line-2">
          <div
            className="h-full origin-left bg-accent/80 transition-transform duration-150 ease-out"
            style={{ transform: `scaleX(${Math.max(0.02, progress)})` }}
          />
        </div>
      </div>

      <p className="mono absolute inset-x-0 bottom-6 text-center text-[10px] tracking-[0.18em] text-line-3">
        点击或按任意键跳过
      </p>
    </div>
  )
}
