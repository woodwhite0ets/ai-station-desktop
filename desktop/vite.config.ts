import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

export default defineConfig({
  plugins: [react(), tailwindcss()],
  // 固定端口（Tauri 2 与 src-tauri 配置一致）。
  // 4190 而不是 5173：5173 常被本机其他项目的 dev server 占用（撞车会 strictPort 直接失败）。
  server: { host: '127.0.0.1', port: 4190, strictPort: true },
  preview: { host: '127.0.0.1', port: 4190, strictPort: true },
  build: { target: 'chrome105', outDir: 'dist', sourcemap: false },
})
