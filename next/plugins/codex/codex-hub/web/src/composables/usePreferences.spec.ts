import { beforeEach, describe, expect, it } from 'vitest'
import {
  LOCALE_STORAGE_KEY,
  THEME_STORAGE_KEY,
  initPreferences,
  localizeBilingualMessage,
  setLocale,
  setTheme,
  t,
  toggleLocale,
  toggleTheme,
  usePreferences
} from './usePreferences'

function ensureDomAndStorage(): void {
  if (typeof globalThis.localStorage === 'undefined' || typeof globalThis.localStorage.getItem !== 'function') {
    const store = new Map<string, string>()
    Object.defineProperty(globalThis, 'localStorage', {
      configurable: true,
      value: {
        getItem: (k: string) => store.get(k) ?? null,
        setItem: (k: string, v: string) => {
          store.set(k, String(v))
        },
        removeItem: (k: string) => {
          store.delete(k)
        },
        clear: () => {
          store.clear()
        }
      }
    })
  }
  if (typeof globalThis.document === 'undefined') {
    const classes = new Set<string>()
    Object.defineProperty(globalThis, 'document', {
      configurable: true,
      value: {
        documentElement: {
          lang: '',
          dataset: {} as Record<string, string>,
          style: { colorScheme: '' },
          classList: {
            toggle: (cls: string, force?: boolean) => {
              const shouldAdd = force === undefined ? !classes.has(cls) : force
              if (shouldAdd) classes.add(cls)
              else classes.delete(cls)
              return shouldAdd
            },
            contains: (cls: string) => classes.has(cls),
            remove: (cls: string) => {
              classes.delete(cls)
            }
          }
        }
      }
    })
  }
}

describe('usePreferences composable', () => {
  beforeEach(() => {
    ensureDomAndStorage()
    localStorage.removeItem(LOCALE_STORAGE_KEY)
    localStorage.removeItem(THEME_STORAGE_KEY)
    document.documentElement.lang = ''
    document.documentElement.classList.remove('dark')
    delete document.documentElement.dataset.theme
    document.documentElement.style.colorScheme = ''
    initPreferences()
  })

  it('persists locale in localStorage (cxh.locale) and syncs <html lang>', () => {
    const prefs = usePreferences()

    setLocale('en')
    expect(prefs.locale.value).toBe('en')
    expect(localStorage.getItem('cxh.locale')).toBe('en')
    expect(document.documentElement.lang).toBe('en')

    setLocale('zh')
    expect(prefs.locale.value).toBe('zh')
    expect(localStorage.getItem('cxh.locale')).toBe('zh')
    expect(document.documentElement.lang).toBe('zh-CN')

    expect(toggleLocale()).toBe('en')
    expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe('en')
    expect(document.documentElement.lang).toBe('en')

    localStorage.setItem(LOCALE_STORAGE_KEY, 'zh-CN')
    initPreferences()
    expect(prefs.locale.value).toBe('zh')
    expect(document.documentElement.lang).toBe('zh-CN')
  })

  it('persists theme in localStorage (cxh.theme) and syncs <html class="dark">', () => {
    const prefs = usePreferences()

    setTheme('dark')
    expect(prefs.theme.value).toBe('dark')
    expect(prefs.isDark.value).toBe(true)
    expect(localStorage.getItem('cxh.theme')).toBe('dark')
    expect(document.documentElement.classList.contains('dark')).toBe(true)
    expect(document.documentElement.dataset.theme).toBe('dark')
    expect(document.documentElement.style.colorScheme).toBe('dark')

    setTheme('light')
    expect(prefs.theme.value).toBe('light')
    expect(prefs.isDark.value).toBe(false)
    expect(localStorage.getItem('cxh.theme')).toBe('light')
    expect(document.documentElement.classList.contains('dark')).toBe(false)
    expect(document.documentElement.dataset.theme).toBe('light')
    expect(document.documentElement.style.colorScheme).toBe('light')

    expect(toggleTheme()).toBe('dark')
    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe('dark')
    expect(document.documentElement.classList.contains('dark')).toBe(true)

    localStorage.setItem(THEME_STORAGE_KEY, 'light')
    initPreferences()
    expect(prefs.theme.value).toBe('light')
    expect(document.documentElement.classList.contains('dark')).toBe(false)
  })

  it('interpolates parameters in t() across zh and en locales', () => {
    setLocale('zh')
    expect(t('common.requestFailedHttp', { status: 502 })).toBe('请求失败 (HTTP 502)')
    expect(t('overview.attentionSub', { rateLimited: 2, authExpired: 1, error: 3 })).toBe(
      '限流 2 · 凭证失效 1 · 异常 3'
    )

    setLocale('en')
    expect(t('common.requestFailedHttp', { status: 502 })).toBe('Request failed (HTTP 502)')
    expect(t('overview.attentionSub', { rateLimited: 2, authExpired: 1, error: 3 })).toBe(
      'Rate-limited 2 · Auth expired 1 · Error 3'
    )
  })

  it('formats bilingual backend error messages via localizeBilingualMessage()', () => {
    const rawSimple = 'settings must be a JSON object / 设置必须是 JSON 对象'
    const rawMulti =
      'invalid configuration: originator: must not contain control characters / 不能包含控制字符; ws_max_connections: out of range / 超出范围'

    setLocale('zh')
    expect(localizeBilingualMessage('plain single-language error')).toBe('plain single-language error')
    expect(localizeBilingualMessage(rawSimple)).toBe('设置必须是 JSON 对象')
    expect(localizeBilingualMessage(rawMulti)).toBe(
      '配置参数无效：originator: 不能包含控制字符；ws_max_connections: 超出范围'
    )

    setLocale('en')
    expect(localizeBilingualMessage('plain single-language error')).toBe('plain single-language error')
    expect(localizeBilingualMessage(rawSimple)).toBe('settings must be a JSON object')
    expect(localizeBilingualMessage(rawMulti)).toBe(
      'Invalid configuration: originator: must not contain control characters; ws_max_connections: out of range'
    )
  })
})
