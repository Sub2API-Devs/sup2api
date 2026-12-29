import { createHubKit, type MessageKey as KitMessageKey } from '@subhub/web-kit'
import { messages } from '@/i18n/messages'

/** The shared console with the names of antigravity-hub. Never change the storage keys: it signs everybody out. */
export const kit = createHubKit({
  brand: { logoText: 'AG', hubName: 'Antigravity Hub', platform: 'Google AI / Antigravity' },
  keyPrefixes: { admin: 'agh_adm_', account: 'agh_ak_' },
  storageKeys: {
    localeKey: 'antigravity_hub_locale',
    themeKey: 'antigravity_hub_theme',
    autoRefreshKey: 'antigravity_hub_auto_refresh',
    tokenStorageKey: 'antigravity_hub_token',
    userStorageKey: 'antigravity_hub_user'
  },
  messages
})

export type MessageKey = KitMessageKey<typeof messages.zh>

export const { t, localizeBilingualMessage } = kit.preferences
export const { apiRequest, describeError, getAuthToken, setAuthSession, useCurrentUser } = kit.client
export const { copyToClipboard } = kit.keyTools
export const { useAutoRefreshState, useAutoRefreshSubscription } = kit.autoRefresh
