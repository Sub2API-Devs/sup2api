import { watch, type Component } from 'vue'
import { createRouter, createWebHistory, type Router, type RouteRecordRaw, type RouterHistory } from 'vue-router'
import AppLayout from '../components/AppLayout.vue'
import type { HubKit } from '../kit'
import ApiKeysView from '../views/ApiKeysView.vue'
import LoginView from '../views/LoginView.vue'

declare module 'vue-router' {
  interface RouteMeta {
    public?: boolean
    /** Message key of the page title. */
    titleKey?: string
  }
}

export interface HubRouterOptions {
  /** Only its session, language and brand are used, so a kit with any message catalog fits. */
  kit: Pick<HubKit, 'brand'> & {
    client: Pick<HubKit['client'], 'getAuthToken' | 'setUnauthorizedHandler'>
    preferences: Pick<HubKit['preferences'], 'locale' | 'translate'>
  }
  /** The Hub's own pages. */
  accountsView: Component
  settingsView: Component
  /** Further pages inside the frame; add their entries to the kit's nav. */
  extraRoutes?: RouteRecordRaw[]
  /** The page shown after signing in (default /accounts). */
  homePath?: string
  history?: RouterHistory
}

/** Creates the console's router: sign-in guard, page frame, shared pages and document titles. */
export function createHubRouter(options: HubRouterOptions): Router {
  const { kit, homePath = '/accounts', extraRoutes = [], history = createWebHistory() } = options
  const { client, preferences } = kit

  const router = createRouter({
    history,
    routes: [
      {
        path: '/login',
        name: 'login',
        component: LoginView,
        props: { homePath },
        meta: { public: true, titleKey: 'nav.login' }
      },
      {
        path: '/',
        component: AppLayout,
        redirect: homePath,
        children: [
          { path: 'accounts', name: 'accounts', component: options.accountsView, meta: { titleKey: 'nav.accounts' } },
          { path: 'api-keys', name: 'api-keys', component: ApiKeysView, meta: { titleKey: 'nav.apiKeys' } },
          { path: 'settings', name: 'settings', component: options.settingsView, meta: { titleKey: 'nav.settings' } },
          ...extraRoutes
        ]
      },
      { path: '/:pathMatch(.*)*', redirect: homePath }
    ]
  })

  function syncDocumentTitle(): void {
    const service = preferences.translate('app.serviceBadge')
    const { titleKey } = router.currentRoute.value.meta
    document.title = titleKey ? `${preferences.translate(titleKey)} · ${service}` : service
  }

  router.beforeEach((to) => {
    const signedIn = Boolean(client.getAuthToken())
    if (!to.meta.public && !signedIn) return { path: '/login' }
    if (to.path === '/login' && signedIn) return { path: homePath }
    return true
  })
  router.afterEach(syncDocumentTitle)
  watch(preferences.locale, syncDocumentTitle)

  client.setUnauthorizedHandler(() => {
    if (router.currentRoute.value.path !== '/login') void router.replace('/login')
  })
  return router
}
