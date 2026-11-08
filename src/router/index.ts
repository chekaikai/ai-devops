import { createRouter, createWebHistory } from 'vue-router'
import { useAuthStore } from '@/stores/auth'

const PLATFORM_NAME = 'devops运维平台'

const router = createRouter({
  history: createWebHistory(),
  routes: [
    {
      path: '/login',
      name: 'login',
      component: () => import('@/pages/LoginPage.vue'),
      meta: { public: true, title: '登录' },
    },
    {
      path: '/',
      component: () => import('@/layouts/AppLayout.vue'),
      children: [
        { path: '', name: 'dashboard', component: () => import('@/pages/DashboardPage.vue'), meta: { title: '运行总览' } },
        { path: 'hosts', name: 'hosts', component: () => import('@/pages/HostsPage.vue'), meta: { title: '主机管理' } },
        { path: 'services', name: 'services', component: () => import('@/pages/ServicesPage.vue'), meta: { title: '服务目录' } },
        { path: 'releases', name: 'releases', component: () => import('@/pages/ReleasesPage.vue'), meta: { title: '服务发布' } },
        {
          path: 'releases/:id',
          name: 'release-detail',
          component: () => import('@/pages/ReleaseDetailPage.vue'),
          meta: { title: '发布详情' },
        },
        { path: 'approvals', name: 'approvals', component: () => import('@/pages/ApprovalsPage.vue'), meta: { title: '审批中心' } },
        { path: 'configs', name: 'configs', component: () => import('@/pages/ConfigsPage.vue'), meta: { title: '配置管理' } },
        { path: 'integrations', name: 'integrations', component: () => import('@/pages/IntegrationsPage.vue'), meta: { title: '集成管理' } },
        { path: 'registries', name: 'registries', component: () => import('@/pages/RegistriesPage.vue'), meta: { title: '镜像仓库' } },
        { path: 'monitor', name: 'monitor', component: () => import('@/pages/MonitorPage.vue'), meta: { title: '监控大屏' } },
        { path: 'monitor-config', name: 'monitor-config', component: () => import('@/pages/MonitorConfigPage.vue'), meta: { title: '自定义监控' } },
        { path: 'k8s', name: 'k8s', component: () => import('@/pages/K8sPage.vue'), meta: { title: 'K8s 集群' } },
        { path: 'aiops', name: 'aiops', component: () => import('@/pages/AiopsPage.vue'), meta: { title: 'AIOps 智能运维' } },
        {
          path: 'audit',
          name: 'audit',
          component: () => import('@/pages/AuditPage.vue'),
          meta: { title: '操作审计', adminOnly: true },
        },
        {
          path: 'users',
          name: 'users',
          component: () => import('@/pages/UsersPage.vue'),
          meta: { title: '用户与权限', adminOnly: true },
        },
        {
          path: 'settings',
          name: 'settings',
          component: () => import('@/pages/SettingsPage.vue'),
          meta: { title: '设置', adminOnly: true },
        },
      ],
    },
    { path: '/:pathMatch(.*)*', redirect: '/' },
  ],
})

router.beforeEach(async (to) => {
  const auth = useAuthStore()
  if (!auth.ready) await auth.bootstrap()

  if (to.meta.public) {
    return auth.user && to.name === 'login' ? { name: 'dashboard' } : true
  }
  if (!auth.user) {
    return { name: 'login', query: { redirect: to.fullPath } }
  }
  if (to.meta.adminOnly && !auth.isAdmin) {
    return { name: 'dashboard' }
  }
  return true
})

router.afterEach((to) => {
  const title = (to.meta.title as string | undefined) ?? ''
  document.title = title ? `${title} · ${PLATFORM_NAME}` : PLATFORM_NAME
})

export default router
