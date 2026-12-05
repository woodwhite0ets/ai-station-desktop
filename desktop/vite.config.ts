import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

// 开发期把同源 /api 代理到 daemon。目标地址只存在于构建/开发工具链里，
// 运行时代码永远按同源相对路径请求；换机器用 AI_STATION_API 覆盖即可。
const apiTarget = process.env.AI_STATION_API || 'http://127.0.0.1:7777'
const proxy = { '/api': { target: apiTarget, changeOrigin: false } }

export default defineConfig({
  plugins: [react(), tailwindcss()],
  // 固定端口（Tauri 2 与 src-tauri 配置一致）。
  // 4190 而不是 5173：5173 常被本机其他项目的 dev server 占用（撞车会 strictPort 直接失败）。
  server: {
    host: '127.0.0.1',
    port: 4190,
    strictPort: true,
    proxy,
    // 读仓库根的 config/links.example.json 作为快捷链接唯一真源
    fs: { allow: ['..'] },
  },
  preview: { host: '127.0.0.1', port: 4190, strictPort: true, proxy },
  build: { target: 'chrome105', outDir: 'dist', sourcemap: false },
})
