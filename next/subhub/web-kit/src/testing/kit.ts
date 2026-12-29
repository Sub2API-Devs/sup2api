import { createHubKit } from '../kit'
import { mergeMessages } from '../i18n/messages'

/** The names the deployed Codex console stores and shows: moving it onto the kit must not sign anybody out. */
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
  messages: mergeMessages({
    zh: { app: { brandSub: '单客户端会话中心' }, overview: { attentionSub: '限流 {rateLimited} · 异常 {error}' } },
    en: { app: { brandSub: 'Single-Client Session Hub' }, overview: { attentionSub: 'Rate-limited {rateLimited} · Error {error}' } }
  })
})
