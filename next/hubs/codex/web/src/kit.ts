import { createHubKit, type MessageKey as KitMessageKey } from '@subhub/web-kit'
import { messages } from '@/i18n/messages'

/** The shared console with the names of codex-hub. The storage keys are those of the deployed console: never change them. */
export const kit = createHubKit({
  brand: { logoText: 'CH', hubName: 'Codex Hub', platform: 'Codex' },
  keyPrefixes: { admin: 'cxh_adm_', account: 'cxh_ak_' },
  storageKeys: {
    localeKey: 'cxh.locale',
    themeKey: 'cxh.theme',
    autoRefreshKey: 'codex_hub_auto_refresh',
    tokenStorageKey: 'codex_hub_token',
    userStorageKey: 'codex_hub_user'
  },
  messages
})

export type MessageKey = KitMessageKey<typeof messages.zh>

export const { t, setLocale, localizeBilingualMessage } = kit.preferences
export const { apiRequest, describeError, getAuthToken, setAuthSession, clearAuthSession, useCurrentUser } = kit.client
export const { testProxy } = kit.adminApi
export const { copyToClipboard, maskApiKey } = kit.keyTools
export const { useAutoRefreshSubscription } = kit.autoRefresh
