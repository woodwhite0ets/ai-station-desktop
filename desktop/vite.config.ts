import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

export default defineConfig({
  plugins: [react(), tailwindcss()],
  // Tauri 2 使用固定端口，dev 端口保持一致便于 src-tauri 配置
  server: { port: 5173, strictPort: true },
  build: { target: 'chrome105', outDir: 'dist', sourcemap: false },
})
