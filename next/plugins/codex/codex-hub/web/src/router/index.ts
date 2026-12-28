import { createRouter, createWebHistory } from 'vue-router'
import { getAuthToken, setUnauthorizedHandler } from '@/api/client'
import AppLayout from '@/components/AppLayout.vue'
import LoginView from '@/views/LoginView.vue'
import AccountsView from '@/views/AccountsView.vue'
import ApiKeysView from '@/views/ApiKeysView.vue'
import SettingsView from '@/views/SettingsView.vue'

const router = createRouter({
  history: createWebHistory(),
  routes: [
    {
      path: '/login',
      name: 'login',
      component: LoginView,
      meta: { public: true, title: '管理员登录' }
    },
    {
      path: '/',
      component: AppLayout,
      redirect: '/accounts',
      children: [
        {
          path: 'accounts',
          name: 'accounts',
          component: AccountsView,
          meta: { title: '账号状态大盘' }
        },
        {
          path: 'api-keys',
          name: 'api-keys',
          component: ApiKeysView,
          meta: { title: '管理 API Key' }
        },
        {
          path: 'settings',
          name: 'settings',
          component: SettingsView,
          meta: { title: '全局客户端与遥测设置' }
        }
      ]
    },
    {
      path: '/:pathMatch(.*)*',
      redirect: '/accounts'
    }
  ]
})

router.beforeEach((to) => {
  const hasToken = Boolean(getAuthToken())
  if (!to.meta.public && !hasToken) {
    return { path: '/login' }
  }
  if (to.path === '/login' && hasToken) {
    return { path: '/accounts' }
  }
  return true
})

router.afterEach((to) => {
  const pageTitle = typeof to.meta.title === 'string' ? to.meta.title : ''
  document.title = pageTitle
    ? `${pageTitle} · Codex Hub 单客户端反代中心`
    : 'Codex Hub · 单客户端反代中心'
})

setUnauthorizedHandler(() => {
  if (router.currentRoute.value.path !== '/login') {
    void router.replace('/login')
  }
})

export default router
