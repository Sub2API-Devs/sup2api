import { computed, readonly, ref, type ComputedRef, type DeepReadonly, type Ref } from 'vue'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import enUs from 'element-plus/es/locale/lang/en'
import { pickBilingualClauses } from '../i18n/bilingual'
import type { BaseMessages, MessageCatalog } from '../i18n/messages'

export type Locale = 'zh' | 'en'
export type Theme = 'light' | 'dark'
export type MessageParams = Record<string, string | number>

type DotPaths<T, Prefix extends string = ''> = {
  [K in keyof T & string]: T[K] extends string ? `${Prefix}${K}` : DotPaths<T[K], `${Prefix}${K}.`>
}[keyof T & string]

/** "section.key" paths of a message catalog. */
export type MessageKey<S = BaseMessages> = DotPaths<S>

export interface PreferencesOptions<S> {
  storageKeys: { localeKey: string; themeKey: string }
  messages: MessageCatalog<S>
  /** Parameters every message may use, such as the Hub's name. */
  params?: MessageParams
}

export interface Preferences<S = BaseMessages> {
  locale: DeepReadonly<Ref<Locale>>
  theme: DeepReadonly<Ref<Theme>>
  isDark: ComputedRef<boolean>
  elLocale: ComputedRef<typeof zhCn>
  t: (key: MessageKey<S>, params?: MessageParams) => string
  /** t for keys that are only known at run time, such as a route's titleKey. */
  translate: (key: string, params?: MessageParams) => string
  localizeBilingualMessage: (raw: string) => string
  /** Reads the stored or system choice again and applies it to <html>; call it once before mounting. */
  initPreferences: () => void
  setLocale: (locale: Locale) => void
  toggleLocale: () => Locale
  setTheme: (theme: Theme) => void
  toggleTheme: () => Theme
}

const INVALID_CONFIG_PREFIX = 'invalid configuration: '

function normalizeLocale(raw: string | null): Locale | null {
  const lower = (raw ?? '').trim().toLowerCase()
  if (lower === 'zh' || lower.startsWith('zh-')) return 'zh'
  if (lower === 'en' || lower.startsWith('en-')) return 'en'
  return null
}

function normalizeTheme(raw: string | null): Theme | null {
  const lower = (raw ?? '').trim().toLowerCase()
  return lower === 'light' || lower === 'dark' ? lower : null
}

function readStorage(key: string): string | null {
  try {
    return localStorage.getItem(key)
  } catch {
    return null
  }
}

function writeStorage(key: string, value: string): void {
  try {
    localStorage.setItem(key, value)
  } catch {
    // Private mode or quota: the choice then lasts for this page only.
  }
}

function applyLocale(locale: Locale): void {
  document.documentElement.lang = locale === 'zh' ? 'zh-CN' : 'en'
}

function applyTheme(theme: Theme): void {
  const root = document.documentElement
  root.classList.toggle('dark', theme === 'dark')
  root.dataset.theme = theme
  root.style.colorScheme = theme
}

function lookupPath(dict: unknown, path: string): string | undefined {
  let cur = dict
  for (const part of path.split('.')) {
    if (!cur || typeof cur !== 'object') return undefined
    cur = (cur as Record<string, unknown>)[part]
  }
  return typeof cur === 'string' ? cur : undefined
}

/** Creates the language and theme state of one console. Create it once, at module level. */
export function createPreferences<S = BaseMessages>(options: PreferencesOptions<S>): Preferences<S> {
  const { storageKeys, messages, params: sharedParams = {} } = options

  const detectLocale = (): Locale =>
    normalizeLocale(readStorage(storageKeys.localeKey)) ??
    (navigator.language.toLowerCase().startsWith('zh') ? 'zh' : 'en')
  const detectTheme = (): Theme =>
    normalizeTheme(readStorage(storageKeys.themeKey)) ??
    (window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light')

  const locale = ref<Locale>(detectLocale())
  const theme = ref<Theme>(detectTheme())

  function setLocale(next: Locale): void {
    locale.value = next
    writeStorage(storageKeys.localeKey, next)
    applyLocale(next)
  }

  function setTheme(next: Theme): void {
    theme.value = next
    writeStorage(storageKeys.themeKey, next)
    applyTheme(next)
  }

  function translate(key: string, params?: MessageParams): string {
    const template = lookupPath(messages[locale.value], key) ?? lookupPath(messages.en, key) ?? key
    const all: MessageParams = { ...sharedParams, ...params }
    return template.replace(/\{(\w+)\}/g, (match, name: string) => (Object.hasOwn(all, name) ? String(all[name]) : match))
  }

  /**
   * Formats bilingual backend messages ("English / Chinese", or several "field: English / Chinese"
   * clauses) in the active locale while leaving single-language messages untouched.
   */
  function localizeBilingualMessage(raw: string): string {
    const isConfigError = raw.startsWith(INVALID_CONFIG_PREFIX)
    const body = isConfigError ? raw.slice(INVALID_CONFIG_PREFIX.length) : raw
    const clauses = pickBilingualClauses(body, locale.value)
    if (!clauses) return raw
    return (isConfigError ? translate('common.invalidConfigPrefix') : '') + clauses.join(translate('common.clauseSeparator'))
  }

  return {
    locale: readonly(locale),
    theme: readonly(theme),
    isDark: computed(() => theme.value === 'dark'),
    elLocale: computed(() => (locale.value === 'zh' ? zhCn : enUs)),
    t: translate,
    translate,
    localizeBilingualMessage,
    initPreferences() {
      locale.value = detectLocale()
      theme.value = detectTheme()
      applyLocale(locale.value)
      applyTheme(theme.value)
    },
    setLocale,
    toggleLocale() {
      setLocale(locale.value === 'zh' ? 'en' : 'zh')
      return locale.value
    },
    setTheme,
    toggleTheme() {
      setTheme(theme.value === 'dark' ? 'light' : 'dark')
      return theme.value
    }
  }
}
