import { createRouter, createWebHistory } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import { i18n } from '@/i18n'

const router = createRouter({
  history: createWebHistory(),
  routes: [
    {
      path: '/login',
      name: 'login',
      component: () => import('@/pages/LoginPage.vue'),
      meta: { public: true, titleKey: 'login.title' },
    },
    {
      path: '/',
      component: () => import('@/layouts/AppLayout.vue'),
      children: [
        { path: '', name: 'dashboard', component: () => import('@/pages/DashboardPage.vue'), meta: { titleKey: 'menu.dashboard' } },
        { path: 'hosts', name: 'hosts', component: () => import('@/pages/HostsPage.vue'), meta: { titleKey: 'menu.hosts' } },
        { path: 'services', name: 'services', component: () => import('@/pages/ServicesPage.vue'), meta: { titleKey: 'menu.services' } },
        { path: 'releases', name: 'releases', component: () => import('@/pages/ReleasesPage.vue'), meta: { titleKey: 'menu.releases' } },
        {
          path: 'releases/:id',
          name: 'release-detail',
          component: () => import('@/pages/ReleaseDetailPage.vue'),
          meta: { titleKey: 'menu.releaseDetail' },
        },
        { path: 'approvals', name: 'approvals', component: () => import('@/pages/ApprovalsPage.vue'), meta: { titleKey: 'menu.approvals' } },
        { path: 'configs', name: 'configs', component: () => import('@/pages/ConfigsPage.vue'), meta: { titleKey: 'menu.configs' } },
        { path: 'integrations', name: 'integrations', component: () => import('@/pages/IntegrationsPage.vue'), meta: { titleKey: 'menu.integrations' } },
        { path: 'registries', name: 'registries', component: () => import('@/pages/RegistriesPage.vue'), meta: { titleKey: 'menu.registries' } },
        { path: 'monitor', name: 'monitor', component: () => import('@/pages/MonitorPage.vue'), meta: { titleKey: 'menu.monitor' } },
        { path: 'monitor-config', name: 'monitor-config', component: () => import('@/pages/MonitorConfigPage.vue'), meta: { titleKey: 'menu.monitorConfig' } },
        { path: 'k8s', name: 'k8s', component: () => import('@/pages/K8sPage.vue'), meta: { titleKey: 'menu.k8s' } },
        { path: 'aiops', name: 'aiops', component: () => import('@/pages/AiopsPage.vue'), meta: { titleKey: 'menu.aiops' } },
        {
          path: 'audit',
          name: 'audit',
          component: () => import('@/pages/AuditPage.vue'),
          meta: { titleKey: 'menu.audit', adminOnly: true },
        },
        {
          path: 'users',
          name: 'users',
          component: () => import('@/pages/UsersPage.vue'),
          meta: { titleKey: 'menu.users', adminOnly: true },
        },
        {
          path: 'settings',
          name: 'settings',
          component: () => import('@/pages/SettingsPage.vue'),
          meta: { titleKey: 'menu.settings', adminOnly: true },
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

/** 用当前语言刷新浏览器标题；路由切换与语言切换都会调用。 */
export function syncDocumentTitle() {
  const titleKey = router.currentRoute.value.meta.titleKey as string | undefined
  const platformName = i18n.global.t('layout.brandName')
  const title = titleKey ? i18n.global.t(titleKey) : ''
  document.title = title ? `${title} · ${platformName}` : platformName
}

router.afterEach(() => syncDocumentTitle())

export default router
