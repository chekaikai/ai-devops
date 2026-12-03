import { fileURLToPath, URL } from 'node:url'
import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import Components from 'unplugin-vue-components/vite'
import { ElementPlusResolver } from 'unplugin-vue-components/resolvers'
import ElementPlus from 'unplugin-element-plus/vite'

export default defineConfig(({ mode }) => {
  // 本机开发环境对文件删除 / esbuild 写临时文件有限制，默认关闭清理与压缩；
  // CI（自动带 CI=true）或显式 `npm run build:release` 时走完整生产构建。
  const release = mode === 'release' || Boolean(process.env.CI)

  return {
    plugins: [
      vue(),
      // Element Plus 组件按需引入（模板里的 <el-*> 自动注册并带上样式）。
      Components({
        resolvers: [ElementPlusResolver({ importStyle: 'css' })],
        // 不生成 components.d.ts：现有页面依赖未严格类型的 el-table 插槽，
        // 生成声明会把 DefaultRow 类型带进来，导致大量与本次改造无关的类型报错。
        dts: false,
      }),
      // 为 `import { ElMessage } from 'element-plus'` 这类显式导入注入样式。
      ElementPlus({}),
    ],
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
      // release 构建下清空 outDir，避免旧哈希产物堆积。
      emptyOutDir: release,
      // 目标保持 esnext：跳过 esbuild 的语法降级阶段（该阶段需要写临时文件），
      // 现代浏览器原生支持这些语法，产物体积差异可以忽略。
      target: 'esnext',
      // 压缩也走 esbuild，同样会写临时文件，在当前开发机上被安全策略拦截，
      // 因此本地默认关闭；release 构建开启（体积约减少 70%）。
      minify: release ? 'esbuild' : false,
      chunkSizeWarningLimit: 900,
      rollupOptions: {
        output: {
          manualChunks(id) {
            // 只把真正用到的 Element Plus 模块归到一个 vendor chunk，
            // 不要写死入口 'element-plus'，否则会把整包重新拉进来。
            if (id.includes('node_modules/element-plus')) return 'element'
            // xterm 只在打开终端时才需要，单独切出去避免拖慢首屏。
            if (id.includes('node_modules/@xterm/')) return 'xterm'
          },
        },
      },
    },
  }
})
