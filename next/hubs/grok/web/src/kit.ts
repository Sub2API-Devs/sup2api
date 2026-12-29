import { createHubKit, type MessageKey as KitMessageKey } from '@subhub/web-kit'
import { messages } from '@/i18n/messages'

/** The shared console with the names of grok-hub. The storage keys must stay as they are, or every administrator is signed out. */
export const kit = createHubKit({
  brand: { logoText: 'GH', hubName: 'Grok Hub', platform: 'Grok' },
  keyPrefixes: { admin: 'gkh_adm_', account: 'gkh_ak_' },
  storageKeys: {
    localeKey: 'gkh.locale',
    themeKey: 'gkh.theme',
    autoRefreshKey: 'grok_hub_auto_refresh',
    tokenStorageKey: 'grok_hub_token',
    userStorageKey: 'grok_hub_user'
  },
  messages
})

export type MessageKey = KitMessageKey<typeof messages.zh>

export const { t, localizeBilingualMessage } = kit.preferences
export const { apiRequest, describeError, getAuthToken, setAuthSession, useCurrentUser } = kit.client
export const { copyToClipboard, maskApiKey } = kit.keyTools
export const { useAutoRefreshSubscription } = kit.autoRefresh
