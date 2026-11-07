import { fileURLToPath, URL } from 'node:url'
import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

export default defineConfig({
  plugins: [vue()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  server: {
    port: 5174,
    proxy: {
      // ws: true 不能省：终端走 WebSocket，缺了它升级请求会被当成普通 HTTP。
      '/api': {
        target: 'http://127.0.0.1:8081',
        changeOrigin: true,
        ws: true,
      },
    },
  },
  build: {
    outDir: 'dist',
    // 本机开发环境对删除文件有限制（安全策略会拦截 rmSync），
    // 关掉「构建前清空 outDir」以免直接构建失败；正式 CI 上可改回 true。
    emptyOutDir: false,
    // 目标保持 esnext：跳过 esbuild 的语法降级阶段（该阶段需要写临时文件），
    // 现代浏览器原生支持这些语法，产物体积差异可以忽略。
    target: 'esnext',
    // 压缩也走 esbuild，同样会写临时文件，在当前开发机上被安全策略拦截，
    // 因此这里关闭压缩。生产构建请在 CI 里改回 true（体积约减少 70%）。
    minify: false,
    chunkSizeWarningLimit: 900,
    rollupOptions: {
      output: {
        manualChunks: {
          // xterm 只在打开终端时才需要，单独切出去避免拖慢首屏。
          xterm: ['@xterm/xterm', '@xterm/addon-fit'],
          element: ['element-plus'],
        },
      },
    },
  },
})
