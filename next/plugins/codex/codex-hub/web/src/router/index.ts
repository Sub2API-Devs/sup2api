import { watch } from 'vue'
import { createRouter, createWebHistory } from 'vue-router'
import { getAuthToken, setUnauthorizedHandler } from '@/api/client'
import { usePreferences, type MessageKey } from '@/composables/usePreferences'
import AppLayout from '@/components/AppLayout.vue'
import LoginView from '@/views/LoginView.vue'
import AccountsView from '@/views/AccountsView.vue'
import ApiKeysView from '@/views/ApiKeysView.vue'
import SettingsView from '@/views/SettingsView.vue'

declare module 'vue-router' {
  interface RouteMeta {
    public?: boolean
    titleKey?: MessageKey
  }
}

const { locale, t } = usePreferences()

const router = createRouter({
  history: createWebHistory(),
  routes: [
    {
      path: '/login',
      name: 'login',
      component: LoginView,
      meta: { public: true, titleKey: 'nav.login' }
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
          meta: { titleKey: 'nav.accounts' }
        },
        {
          path: 'api-keys',
          name: 'api-keys',
          component: ApiKeysView,
          meta: { titleKey: 'nav.apiKeys' }
        },
        {
          path: 'settings',
          name: 'settings',
          component: SettingsView,
          meta: { titleKey: 'nav.settings' }
        }
      ]
    },
    {
      path: '/:pathMatch(.*)*',
      redirect: '/accounts'
    }
  ]
})

function syncDocumentTitle(route: { meta?: { titleKey?: MessageKey } }): void {
  if (typeof document === 'undefined') return
  const serviceBadge = t('app.serviceBadge')
  const titleKey = route?.meta?.titleKey
  const pageTitle = typeof titleKey === 'string' ? t(titleKey) : ''
  document.title = pageTitle ? `${pageTitle} · ${serviceBadge}` : serviceBadge
}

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
  syncDocumentTitle(to)
})

watch(locale, () => {
  syncDocumentTitle(router.currentRoute.value)
})

setUnauthorizedHandler(() => {
  if (router.currentRoute.value.path !== '/login') {
    void router.replace('/login')
  }
})

export default router
