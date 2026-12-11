import { createApp } from 'vue'
import { createPinia } from 'pinia'
import { VueQueryPlugin } from '@tanstack/vue-query'
import {
  ArrowDown,
  ArrowRight,
  Bell,
  Box,
  Brush,
  ChatDotRound,
  Check,
  Coin,
  Connection,
  Cpu,
  DataAnalysis,
  DataBoard,
  DataLine,
  Delete,
  Document,
  Download,
  EditPen,
  Expand,
  Files,
  Fold,
  FullScreen,
  Grid,
  InfoFilled,
  Link,
  Loading,
  Lock,
  MagicStick,
  Message,
  Monitor,
  Moon,
  MoreFilled,
  Odometer,
  OfficeBuilding,
  Operation,
  Platform,
  Plus,
  Position,
  Promotion,
  Refresh,
  RefreshRight,
  Search,
  Setting,
  Stamp,
  Sunny,
  Tickets,
  Timer,
  TrendCharts,
  User,
  UserFilled,
  VideoPause,
  VideoPlay,
  Warning,
  WarningFilled,
} from '@element-plus/icons-vue'

import 'element-plus/theme-chalk/dark/css-vars.css'
import '@/styles.css'

import App from '@/App.vue'
import router from '@/router'
import { i18n } from '@/i18n'
import { applyPalette, getCustomBrand, getPalette, getTheme } from '@/lib/theme'

// 主题要在挂载前落定：index.html 的内联脚本负责首帧，这里保证 SPA 生命周期内一致。
applyPalette(getPalette(), getTheme(), getCustomBrand())

const app = createApp(App)

app.use(createPinia())
app.use(router)
app.use(i18n)
// Element Plus 组件由 unplugin-vue-components 按需引入；
// 组件文案通过 App.vue 里的 el-config-provider 跟随语言切换。
app.use(VueQueryPlugin, {
  queryClientConfig: {
    defaultOptions: {
      queries: {
        // 运维数据变化不算频繁：30 秒内复用缓存，切页面不闪白。
        staleTime: 30_000,
        retry: 1,
        refetchOnWindowFocus: false,
      },
    },
  },
})

// 只注册实际用到的图标（包含菜单 / 分组等通过 :is 动态引用的名称），
// 避免整套图标进入首屏包。
const icons = {
  ArrowDown,
  ArrowRight,
  Bell,
  Box,
  Brush,
  ChatDotRound,
  Check,
  Coin,
  Connection,
  Cpu,
  DataAnalysis,
  DataBoard,
  DataLine,
  Delete,
  Document,
  Download,
  EditPen,
  Expand,
  Files,
  Fold,
  FullScreen,
  Grid,
  InfoFilled,
  Link,
  Loading,
  Lock,
  MagicStick,
  Message,
  Monitor,
  Moon,
  MoreFilled,
  Odometer,
  OfficeBuilding,
  Operation,
  Platform,
  Plus,
  Position,
  Promotion,
  Refresh,
  RefreshRight,
  Search,
  Setting,
  Stamp,
  Sunny,
  Tickets,
  Timer,
  TrendCharts,
  User,
  UserFilled,
  VideoPause,
  VideoPlay,
  Warning,
  WarningFilled,
}

for (const [name, component] of Object.entries(icons)) {
  app.component(name, component)
}

app.mount('#app')
