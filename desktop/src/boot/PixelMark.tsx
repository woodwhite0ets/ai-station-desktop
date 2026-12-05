import { useEffect, useRef } from 'react'
import { MARK_H, MARK_W, PIXEL_MARK } from './markBitmap'

/* 侧栏 / 页头的小号像素企业标：同一份 60×42 位图，按 1:1 画进 canvas，
   再由 CSS 缩放（image-rendering: pixelated），保证任何尺寸都是硬边像素。 */

const LEVEL_COLOR: Record<string, string> = {
  '1': '#4b5a62',
  '2': '#7c8f98',
  '3': '#a9bcc3',
}

export function PixelMark({ height = 20, dim = false }: { height?: number; dim?: boolean }) {
  const ref = useRef<HTMLCanvasElement>(null)

  useEffect(() => {
    const canvas = ref.current
    if (!canvas) return
    const ctx = canvas.getContext('2d')
    if (!ctx) return
    canvas.width = MARK_W
    canvas.height = MARK_H
    ctx.clearRect(0, 0, MARK_W, MARK_H)
    for (let y = 0; y < MARK_H; y++) {
      const row = PIXEL_MARK[y]
      for (let x = 0; x < MARK_W; x++) {
        const color = LEVEL_COLOR[row[x]]
        if (!color) continue
        ctx.fillStyle = color
        ctx.fillRect(x, y, 1, 1)
      }
    }
  }, [])

  return (
    <canvas
      ref={ref}
      aria-hidden="true"
      style={{
        width: (height * MARK_W) / MARK_H,
        height,
        imageRendering: 'pixelated',
        opacity: dim ? 0.55 : 1,
      }}
    />
  )
}
