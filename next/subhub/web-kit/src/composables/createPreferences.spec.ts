import { beforeEach, describe, expect, it, vi } from 'vitest'
import { kit } from '../testing/kit'

const LOCALE_STORAGE_KEY = 'cxh.locale'
const THEME_STORAGE_KEY = 'cxh.theme'
const usePreferences = () => kit.preferences
const { initPreferences, localizeBilingualMessage, setLocale, setTheme, t, toggleLocale, toggleTheme } = kit.preferences

describe('createPreferences', () => {
  beforeEach(() => {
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
    expect(t('overview.attentionSub', { rateLimited: 2, error: 3 })).toBe(
      '限流 2 · 异常 3'
    )

    setLocale('en')
    expect(t('common.requestFailedHttp', { status: 502 })).toBe('Request failed (HTTP 502)')
    expect(t('overview.attentionSub', { rateLimited: 2, error: 3 })).toBe(
      'Rate-limited 2 · Error 3'
    )
  })

  it('fills the brand into the shared copy and lets the Hub override it', () => {
    setLocale('zh')
    expect(t('app.brandName')).toBe('Codex Hub')
    expect(t('app.brandSub')).toBe('单客户端会话中心')
    expect(t('apiKeys.colPrefix')).toBe('密钥前缀 (cxh_adm_...)')
    expect(kit.preferences.translate('no.such.key')).toBe('no.such.key')
    // A message without a value for its placeholder shows it instead of "undefined".
    expect(t('common.copied')).toBe('已复制 {label}')
  })

  it('follows the browser language and colour scheme until a choice is stored', () => {
    const prefs = usePreferences()
    const language = vi.spyOn(navigator, 'language', 'get')
    const matchMedia = vi.spyOn(window, 'matchMedia')
    const mockScheme = (dark: boolean) =>
      matchMedia.mockReturnValue({ matches: dark } as ReturnType<typeof window.matchMedia>)

    language.mockReturnValue('zh-TW')
    mockScheme(true)
    localStorage.clear()
    initPreferences()
    expect([prefs.locale.value, prefs.theme.value]).toEqual(['zh', 'dark'])
    expect(document.documentElement.lang).toBe('zh-CN')
    expect(document.documentElement.classList.contains('dark')).toBe(true)
    expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBeNull()

    language.mockReturnValue('fr-FR')
    mockScheme(false)
    initPreferences()
    expect([prefs.locale.value, prefs.theme.value]).toEqual(['en', 'light'])

    localStorage.setItem(LOCALE_STORAGE_KEY, 'zh')
    localStorage.setItem(THEME_STORAGE_KEY, 'dark')
    initPreferences()
    expect([prefs.locale.value, prefs.theme.value]).toEqual(['zh', 'dark'])
  })

  // [raw backend message, Chinese, English]
  it.each([
    ['plain single-language error', 'plain single-language error', 'plain single-language error'],
    ['settings must be a JSON object / 设置必须是 JSON 对象', '设置必须是 JSON 对象', 'settings must be a JSON object'],
    // Slashes in paths, URLs and "a / b" lists are not the language separator.
    [
      'POST /v1/responses requires stream=true / /v1/responses 仅支持流式请求 (stream=true)',
      '/v1/responses 仅支持流式请求 (stream=true)',
      'POST /v1/responses requires stream=true'
    ],
    [
      'mode must be a / b, see https://x.test/a/b / 模式必须是 a / b',
      '模式必须是 a / b',
      'mode must be a / b, see https://x.test/a/b'
    ],
    ['dial https://x.test/a / b failed', 'dial https://x.test/a / b failed', 'dial https://x.test/a / b failed'],
    ['名称 / 邮箱 不能为空', '名称 / 邮箱 不能为空', '名称 / 邮箱 不能为空'],
    // Details appended after the Chinese half belong to both languages.
    [
      'token endpoint status 401 / 令牌端点返回状态 401: invalid_grant',
      '令牌端点返回状态 401: invalid_grant',
      'token endpoint status 401: invalid_grant'
    ],
    [
      'refresh token refused; authorize the account again / 刷新令牌被拒绝，需重新授权: expired; code: x',
      '刷新令牌被拒绝，需重新授权: expired; code: x',
      'refresh token refused; authorize the account again: expired; code: x'
    ],
    [
      'refresh token refused (invalid_grant); authorize the account again / 刷新令牌被拒绝，需重新授权: token endpoint status 401 / 令牌端点返回状态 401: {"error": "invalid_grant"}',
      '刷新令牌被拒绝，需重新授权: 令牌端点返回状态 401: {"error": "invalid_grant"}',
      'refresh token refused (invalid_grant); authorize the account again: token endpoint status 401: {"error": "invalid_grant"}'
    ],
    [
      'usage endpoint status 502 / 用量接口返回状态 502: 网关错误',
      '用量接口返回状态 502: 网关错误',
      'usage endpoint status 502: 网关错误'
    ],
    [
      'model not available to this account / 账号无权使用该模型 (403)',
      '账号无权使用该模型 (403)',
      'model not available to this account (403)'
    ],
    [
      're-login required (passkey/SSO strong session) / 需要重新登录（passkey/SSO 强会话）: upstream 403',
      '需要重新登录（passkey/SSO 强会话）: upstream 403',
      're-login required (passkey/SSO strong session): upstream 403'
    ],
    // fieldcheck lists, with and without the SDK prefix.
    [
      'invalid configuration: ws_max_connections: ws_max_connections must be at least 1 / ws_max_connections 不能小于 1',
      '配置参数无效：ws_max_connections 不能小于 1',
      'Invalid configuration: ws_max_connections must be at least 1'
    ],
    [
      'invalid configuration: originator: must not contain control characters / 不能包含控制字符; ws_max_connections: out of range / 超出范围',
      '配置参数无效：originator: 不能包含控制字符；ws_max_connections: 超出范围',
      'Invalid configuration: originator: must not contain control characters; ws_max_connections: out of range'
    ],
    [
      'originator: bad value / 取值无效; a/b: needs a / b / 需要 a / b 两项; note: raw only',
      'originator: 取值无效；a/b: 需要 a / b 两项；note: raw only',
      'originator: bad value; a/b: needs a / b; note: raw only'
    ],
    [
      'invalid configuration: : settings must be a JSON object / 设置必须是 JSON 对象',
      '配置参数无效：设置必须是 JSON 对象',
      'Invalid configuration: settings must be a JSON object'
    ]
  ])('localizes backend message %s', (raw, zh, en) => {
    setLocale('zh')
    expect(localizeBilingualMessage(raw)).toBe(zh)
    setLocale('en')
    expect(localizeBilingualMessage(raw)).toBe(en)
  })
})
