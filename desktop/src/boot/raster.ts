/* ============================================================
   像素栅格渲染器（开机动画用）
   ------------------------------------------------------------
   移植自木白官网首屏的 canvas 星点底 + 像素企业标：
   - 全屏栅格（桌面 cell 6px / 窄屏 5px，1px 格缝），10 级灰阶 + 4×4 Bayer 抖动；
   - 稀疏星点（约 1.5%）缓慢闪烁；
   - 中央圆盘柔光 + 60×42 像素标，按亮度阈值点亮；
   - 进页时自上而下的噪声扫描（0.85s）把标识「解析」出来，之后由对角线扫光持续提亮；
   - prefers-reduced-motion 时只画一张终态静帧，不起 rAF。

   与官网的差异只有两处，且都是本应用的需要：
   1. 标识永远居中（官网站随圆盘定位）；
   2. 额外暴露 progress 供宿主决定何时淡出。
   ============================================================ */

import { MARK_H, MARK_W, PIXEL_MARK, RAMP } from './markBitmap'

const LEVELS = 10
const LUT_N = 512
const REVEAL_SEC = 0.9 // 噪声扫描时长（秒）

/* 开机页把标识的亮度整体抬一档：木白首屏的标识坐在圆盘柔光上，
   开机页是整屏近黑，用同一组阈值会偏暗、看不出形状。
   形状、抖动、扫描与扫光规则完全不变，只提高 1/2/3 级的点亮强度。 */
const MARK_T_BOOT = [0, 0.78, 0.9, 0.97]

const rgb = RAMP.map((hex) => [
  parseInt(hex.slice(1, 3), 16),
  parseInt(hex.slice(3, 5), 16),
  parseInt(hex.slice(5, 7), 16),
])
const u32 = new Uint32Array(LEVELS)
rgb.forEach(([r, g, b], k) => {
  u32[k] = (255 << 24) | (b << 16) | (g << 8) | r
})

const LUT = new Float32Array(LUT_N)
for (let n = 0; n < LUT_N; n++) LUT[n] = Math.pow(n / (LUT_N - 1), 1.9) * (LEVELS - 1)

const BAYER = new Float32Array([0, 8, 2, 10, 12, 4, 14, 6, 3, 11, 1, 9, 15, 7, 13, 5])
for (let n = 0; n < 16; n++) BAYER[n] = (BAYER[n] + 0.5) / 16

// 圆心留一点暗核给标识；与官网同一上限。
const TOP_X = LEVELS - 1 - 0.75

const clamp01 = (x: number) => (x <= 0 ? 0 : x >= 1 ? 1 : x)

const HASH = (i: number, j: number) => {
  let h = ((i * 374761393 + j * 668265263) | 0) ^ ((i + j) * 1274126177)
  h = ((h ^ (h >>> 13)) * 1274126177) | 0
  return ((h ^ (h >>> 16)) >>> 0) / 4294967295
}

const levelOf = (v: number, bav: number) => {
  let ix = (v * (LUT_N - 1)) | 0
  if (ix < 0) ix = 0
  else if (ix > LUT_N - 1) ix = LUT_N - 1
  let x = LUT[ix]
  if (x > TOP_X) x = TOP_X
  const k = (x + bav) | 0
  return k > LEVELS - 1 ? LEVELS - 1 : k
}

const shade = (v: number, bav: number) => u32[levelOf(v, bav)]
const shadeFlat = (v: number) => {
  let ix = (v * (LUT_N - 1)) | 0
  if (ix < 0) ix = 0
  else if (ix > LUT_N - 1) ix = LUT_N - 1
  const k = (LUT[ix] + 0.5) | 0
  return u32[k > LEVELS - 1 ? LEVELS - 1 : k]
}

export type RasterScene = {
  /** 开始动画（幂等）。 */
  start: () => void
  stop: () => void
  /** 直接画终态静帧（减动效 / 跳过）。 */
  drawStill: () => void
  /** 0→1 的入场进度，宿主可用来排布文字。 */
  revealProgress: () => number
  /** 窗口尺寸变化后重排并重画一帧。 */
  resize: () => void
}

export function createRasterScene(canvas: HTMLCanvasElement): RasterScene {
  const ctx = canvas.getContext('2d', { alpha: false })
  const grid = document.createElement('canvas')
  const gctx = grid.getContext('2d', { alpha: false })
  if (!ctx || !gctx) {
    return {
      start: () => {},
      stop: () => {},
      drawStill: () => {},
      revealProgress: () => 1,
      resize: () => {},
    }
  }

  let W = 0
  let H = 0
  let cols = 0
  let rows = 0
  let cell = 6
  const gap = 1
  let img: ImageData
  let img32: Uint32Array

  let markCols = 0
  let markRows = 0
  let markX0 = 0
  let markY0 = 0
  let cx = 0
  let cy = 0
  let discR = 0

  let t = 0
  let revAge = REVEAL_SEC * 2 // 默认视为入场已完成
  let rafId = 0
  let last = 0
  let running = false

  function layout() {
    const dpr = Math.min(window.devicePixelRatio || 1, 2)
    W = window.innerWidth
    H = window.innerHeight
    cell = W < 1080 ? 5 : 6
    canvas.style.width = `${W}px`
    canvas.style.height = `${H}px`
    canvas.width = Math.round(W * dpr)
    canvas.height = Math.round(H * dpr)
    ctx!.setTransform(dpr, 0, 0, dpr, 0, 0)

    cols = Math.ceil(W / cell) + 1
    rows = Math.ceil(H / cell) + 1
    grid.width = cols
    grid.height = rows
    img = gctx!.createImageData(cols, rows)
    img32 = new Uint32Array(img.data.buffer)

    // 标识按圆盘比例取整到网格，任何窗口尺寸都等比。
    cx = W / 2
    cy = H / 2
    const markW = Math.min(Math.max(Math.min(W, H) * 0.42, 180), 420)
    discR = markW * 0.8
    markCols = Math.max(1, Math.round(markW / cell))
    markRows = Math.max(1, Math.round((markCols * MARK_H) / MARK_W))
    markX0 = cx - (markCols * cell) / 2
    markY0 = cy - (markRows * cell) / 2
  }

  function discGlow(x: number, y: number) {
    if (discR <= 0) return 0
    const dx = (x - cx) / discR
    const dy = (y - cy) / discR
    const r2 = dx * dx + dy * dy
    if (r2 <= 1) {
      const k = 1 - r2
      return 0.05 + 0.12 * k * k
    }
    if (r2 < 1.16) return 0.03 + (1.16 - r2) * 0.11
    return 0.03
  }

  /** 命中标识时返回该像素点亮后的强度，否则返回 -1。 */
  function markAt(x: number, y: number) {
    const fx = Math.min(x - markX0, markX0 + markCols * cell - x)
    const fy = Math.min(y - markY0, markY0 + markRows * cell - y)
    if (fx <= 0 || fy <= 0) return -1
    const gx = ((x - markX0) / cell) | 0
    const gy = ((y - markY0) / cell) | 0
    const col = Math.min(MARK_W - 1, ((gx * MARK_W) / markCols) | 0)
    const row = Math.min(MARK_H - 1, ((gy * MARK_H) / markRows) | 0)
    const lv = PIXEL_MARK[row].charCodeAt(col) - 48
    if (!lv) return -1
    let v = MARK_T_BOOT[lv]
    const u = (x - cx) * 0.72 + (y - cy) * 0.72
    const ph = ((t * 300) % 820) - 410
    const bd = Math.abs(u - ph)
    if (bd < 130) v += 0.42 * (1 - bd / 130)
    return v
  }

  function draw() {
    if (!img32) return
    const frontY = (revAge / REVEAL_SEC) * (H + 260) - 130
    const revOn = revAge < REVEAL_SEC

    for (let j = 0; j < rows; j++) {
      const y = j * cell + cell * 0.5
      const rowOff = (j & 3) * 4
      const base = j * cols
      const dF = y - frontY
      const rowEdge = revOn && dF > -110 && dF < 110 ? 0.34 * (1 - Math.abs(dF) / 110) : 0
      for (let i = 0; i < cols; i++) {
        const x = i * cell + cell * 0.5
        const bav = BAYER[rowOff + (i & 3)]
        // 星点底
        let v = 0.026
        const h = HASH(i, j)
        if (h > 0.985) {
          const k = (h - 0.985) / 0.015
          const tw = 0.5 + 0.5 * Math.sin(t * 1.4 + HASH(j, i) * 47)
          v = 0.26 + 0.52 * k * tw
        }
        const g = discGlow(x, y)
        if (g > v) v = g

        const em = markAt(x, y)
        if (em >= 0) v = em

        // 入场噪声扫描：扫描线以下先显示噪声，扫过之处才「解析」成标识
        if (revOn && y > frontY) {
          const nz = (i * 73 + j * 151 + ((t * 40) | 0)) & 63
          v = nz > 52 ? 0.22 : 0.045
        }

        if (rowEdge > 0) {
          v += rowEdge
          if (v > 1) v = 1
        }

        img32[base + i] = em >= 0 ? shadeFlat(v) : shade(v, bav)
      }
      void y
    }

    gctx!.putImageData(img, 0, 0)
    ctx!.imageSmoothingEnabled = false
    ctx!.drawImage(grid, 0, 0, cols * cell, rows * cell)

    // 1px 格缝：整块底色描一遍，保持像素栅格的「实心格」质感
    ctx!.beginPath()
    for (let i = 0; i < cols; i++) ctx!.rect(i * cell, 0, gap, H)
    for (let j = 0; j < rows; j++) ctx!.rect(0, j * cell, W, gap)
    ctx!.fillStyle = RAMP[0]
    ctx!.fill()
  }

  function frame(now: number) {
    rafId = 0
    const dt = Math.min((now - last) / 1000, 0.05)
    last = now
    t += dt * 0.24
    revAge += dt
    draw()
    if (running && !document.hidden) rafId = requestAnimationFrame(frame)
  }

  const api: RasterScene = {
    start() {
      if (running) return
      running = true
      last = performance.now()
      rafId = requestAnimationFrame(frame)
    },
    stop() {
      running = false
      if (rafId) cancelAnimationFrame(rafId)
      rafId = 0
    },
    drawStill() {
      revAge = REVEAL_SEC * 2
      t = 1.2
      draw()
    },
    revealProgress() {
      return clamp01(revAge / REVEAL_SEC)
    },
    resize() {
      layout()
      draw()
    },
  }

  layout()
  return api
}
