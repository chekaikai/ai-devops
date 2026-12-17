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
        { path: 'release-history', name: 'release-history', component: () => import('@/pages/ReleaseHistoryPage.vue'), meta: { titleKey: 'deliveryHistory.title' } },
        { path: 'approvals', name: 'approvals', component: () => import('@/pages/ApprovalsPage.vue'), meta: { titleKey: 'menu.approvals' } },
        { path: 'pipelines', name: 'pipelines', component: () => import('@/pages/PipelinesPage.vue'), meta: { titleKey: 'menu.pipelines' } },
        {
          path: 'pipelines/:id',
          name: 'pipeline-detail',
          component: () => import('@/pages/PipelineDetailPage.vue'),
          meta: { titleKey: 'menu.pipelineDetail' },
        },
        {
          path: 'pipeline-executions/:id',
          name: 'pipeline-execution',
          component: () => import('@/pages/PipelineExecutionPage.vue'),
          meta: { titleKey: 'menu.pipelineExecution' },
        },
        { path: 'configs', name: 'configs', component: () => import('@/pages/ConfigsPage.vue'), meta: { titleKey: 'menu.configs' } },
        { path: 'integrations', name: 'integrations', component: () => import('@/pages/IntegrationsPage.vue'), meta: { titleKey: 'menu.integrations' } },
        { path: 'registries', name: 'registries', component: () => import('@/pages/RegistriesPage.vue'), meta: { titleKey: 'menu.registries' } },
        {
          path: 'build-toolchains',
          name: 'build-toolchains',
          component: () => import('@/pages/BuildToolchainsPage.vue'),
          meta: { titleKey: 'menu.buildToolchains', adminOnly: true },
        },
        { path: 'monitor', name: 'monitor', component: () => import('@/pages/MonitorPage.vue'), meta: { titleKey: 'menu.monitorScreen' } },
        { path: 'observability', redirect: '/monitor' },
        { path: 'monitor-config', name: 'monitor-config', component: () => import('@/pages/MonitorConfigPage.vue'), meta: { titleKey: 'menu.monitorConfig' } },
        { path: 'k8s', name: 'k8s', component: () => import('@/pages/K8sPage.vue'), meta: { titleKey: 'menu.k8s' } },
        { path: 'docker', name: 'docker', component: () => import('@/pages/DockerPage.vue'), meta: { titleKey: 'menu.docker' } },
        { path: 'aiops', name: 'aiops', component: () => import('@/pages/AiopsPage.vue'), meta: { titleKey: 'menu.aiops' } },
        { path: 'assistant', name: 'assistant', component: () => import('@/pages/AssistantPage.vue'), meta: { titleKey: 'menu.assistant' } },
        { path: 'aiops/agents', name: 'agent-config', component: () => import('@/pages/AgentConfigPage.vue'), meta: { titleKey: 'aiops.agentConfig' } },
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
          path: 'notifications',
          name: 'notifications',
          component: () => import('@/pages/SettingsPage.vue'),
          meta: { titleKey: 'menu.notifications', adminOnly: true },
        },
        { path: 'settings', redirect: '/notifications' },
        { path: 'api-docs', name: 'api-docs', component: () => import('@/pages/ApiDocsPage.vue'), meta: { titleKey: 'menu.apiDocs' } },
        { path: 'downloads', name: 'downloads', component: () => import('@/pages/DownloadCenterPage.vue'), meta: { titleKey: 'menu.downloadCenter' } },
        {
          path: 'theme-preview',
          name: 'theme-preview',
          component: () => import('@/pages/ThemePreviewPage.vue'),
          meta: { titleKey: 'menu.themePreview', adminOnly: true },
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
