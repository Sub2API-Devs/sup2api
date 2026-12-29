import { inject, type App, type Component, type InjectionKey } from 'vue'
import { Key, Monitor, Setting } from '@element-plus/icons-vue'
import { createAdminApi, type AdminApi } from './api/adminApi'
import { createClient, type HubClient } from './api/createClient'
import { createPreferences, type Preferences } from './composables/createPreferences'
import { createAutoRefresh, type AutoRefresh } from './composables/useAutoRefresh'
import type { BaseMessages, MessageCatalog } from './i18n/messages'
import { createKeyTools, type KeyTools } from './utils/format'

export interface HubBrand {
  /** Two or three letters shown in the logo tile. */
  logoText: string
  /** {hubName} in messages, e.g. "Acme Hub". */
  hubName: string
  /** {platform} in messages, e.g. "Acme". */
  platform: string
}

export interface NavItem {
  path: string
  /** Message key of the menu entry. */
  titleKey: string
  icon: Component
}

export interface HubStorageKeys {
  localeKey: string
  themeKey: string
  autoRefreshKey: string
  tokenStorageKey: string
  userStorageKey: string
}

export interface HubKitOptions<S extends BaseMessages> {
  brand: HubBrand
  /** Prefixes of the keys this Hub issues, shown in hints, e.g. "ach_adm_". */
  keyPrefixes: { admin: string; account: string }
  storageKeys: HubStorageKeys
  /** The shared copy with the Hub's own; see mergeMessages. */
  messages: MessageCatalog<S>
  /** Sidebar entries; accounts, API keys and settings by default. */
  nav?: NavItem[]
}

/** Everything the shared pages need from one Hub console. */
export interface HubKit<S = BaseMessages> {
  brand: HubBrand
  keyPrefixes: { admin: string; account: string }
  nav: NavItem[]
  preferences: Preferences<S>
  client: HubClient<S>
  autoRefresh: AutoRefresh
  adminApi: AdminApi
  keyTools: KeyTools
  /** Makes the kit available to the shared components: app.use(kit). */
  install: (app: App) => void
}

const HUB_KIT: InjectionKey<HubKit> = Symbol('subhub-web-kit')

const DEFAULT_NAV: NavItem[] = [
  { path: '/accounts', titleKey: 'nav.accounts', icon: Monitor },
  { path: '/api-keys', titleKey: 'nav.apiKeys', icon: Key },
  { path: '/settings', titleKey: 'nav.settings', icon: Setting }
]

/** Assembles the kit of one console. Create it once, at module level. */
export function createHubKit<S extends BaseMessages = BaseMessages>(options: HubKitOptions<S>): HubKit<S> {
  const { brand, keyPrefixes, storageKeys, nav = DEFAULT_NAV } = options
  const preferences = createPreferences<S>({
    storageKeys,
    messages: options.messages,
    params: {
      hubName: brand.hubName,
      platform: brand.platform,
      adminKeyPrefix: keyPrefixes.admin,
      accountKeyPrefix: keyPrefixes.account
    }
  })
  const client = createClient<S>({ ...storageKeys, preferences })
  const kit: HubKit<S> = {
    brand,
    keyPrefixes,
    nav,
    preferences,
    client,
    autoRefresh: createAutoRefresh(storageKeys),
    adminApi: createAdminApi(client),
    keyTools: createKeyTools({ t: preferences.translate }),
    install(app) {
      app.provide(HUB_KIT, kit as unknown as HubKit)
    }
  }
  return kit
}

/** The kit installed in the current app. */
export function useHubKit(): HubKit {
  const kit = inject(HUB_KIT)
  if (!kit) throw new Error('web-kit: call app.use(kit) before mounting')
  return kit
}
