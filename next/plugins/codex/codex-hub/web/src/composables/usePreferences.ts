import { computed, readonly, ref } from 'vue'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import enUs from 'element-plus/es/locale/lang/en'
import { messages, type MessageSchema } from '@/i18n/messages'

export type Locale = 'zh' | 'en'
export type Theme = 'light' | 'dark'

export const LOCALE_STORAGE_KEY = 'cxh.locale'
export const THEME_STORAGE_KEY = 'cxh.theme'

type DotPaths<T, Prefix extends string = ''> = {
  [K in keyof T & string]: T[K] extends Record<string, unknown>
    ? DotPaths<T[K], `${Prefix}${K}.`>
    : `${Prefix}${K}`
}[keyof T & string]

export type MessageKey = DotPaths<MessageSchema>

function normalizeLocale(raw: string | null | undefined): Locale | null {
  if (!raw) return null
  const lower = raw.trim().toLowerCase()
  if (lower === 'zh' || lower.startsWith('zh-')) return 'zh'
  if (lower === 'en' || lower.startsWith('en-')) return 'en'
  return null
}

function readStoredLocale(): Locale | null {
  try {
    return normalizeLocale(localStorage.getItem(LOCALE_STORAGE_KEY))
  } catch {
    return null
  }
}

export function detectInitialLocale(): Locale {
  const stored = readStoredLocale()
  if (stored) return stored
  if (import.meta.env.MODE === 'test') return 'zh'
  if (typeof navigator !== 'undefined' && typeof navigator.language === 'string') {
    return navigator.language.toLowerCase().startsWith('zh') ? 'zh' : 'en'
  }
  return 'zh'
}

function readStoredTheme(): Theme | null {
  try {
    const raw = localStorage.getItem(THEME_STORAGE_KEY)?.trim().toLowerCase()
    if (raw === 'light' || raw === 'dark') return raw
    return null
  } catch {
    return null
  }
}

export function detectInitialTheme(): Theme {
  const stored = readStoredTheme()
  if (stored) return stored
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    return window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
  }
  return 'light'
}

const localeState = ref<Locale>(detectInitialLocale())
const themeState = ref<Theme>(detectInitialTheme())

function applyLocaleToDOM(loc: Locale): void {
  if (typeof document !== 'undefined') {
    document.documentElement.lang = loc === 'zh' ? 'zh-CN' : 'en'
  }
}

function applyThemeToDOM(th: Theme): void {
  if (typeof document !== 'undefined') {
    const root = document.documentElement
    root.classList.toggle('dark', th === 'dark')
    root.dataset.theme = th
    root.style.colorScheme = th
  }
}

export function initPreferences(): void {
  localeState.value = detectInitialLocale()
  themeState.value = detectInitialTheme()
  applyLocaleToDOM(localeState.value)
  applyThemeToDOM(themeState.value)
}

export function setLocale(loc: Locale): void {
  localeState.value = loc
  try {
    localStorage.setItem(LOCALE_STORAGE_KEY, loc)
  } catch {
    // Ignore private-mode storage errors
  }
  applyLocaleToDOM(loc)
}

export function toggleLocale(): Locale {
  const next: Locale = localeState.value === 'zh' ? 'en' : 'zh'
  setLocale(next)
  return next
}

export function getLocale(): Locale {
  return localeState.value
}

export function setTheme(th: Theme): void {
  themeState.value = th
  try {
    localStorage.setItem(THEME_STORAGE_KEY, th)
  } catch {
    // Ignore private-mode storage errors
  }
  applyThemeToDOM(th)
}

export function toggleTheme(): Theme {
  const next: Theme = themeState.value === 'dark' ? 'light' : 'dark'
  setTheme(next)
  return next
}

export function getTheme(): Theme {
  return themeState.value
}

function lookupPath(dict: Record<string, unknown>, path: string): string | undefined {
  let cur: unknown = dict
  for (const part of path.split('.')) {
    if (!cur || typeof cur !== 'object') return undefined
    cur = (cur as Record<string, unknown>)[part]
  }
  return typeof cur === 'string' ? cur : undefined
}

export function t(key: MessageKey, params?: Record<string, string | number>): string {
  const active = messages[localeState.value] as unknown as Record<string, unknown>
  const fallback = messages.en as unknown as Record<string, unknown>
  const template = lookupPath(active, key) ?? lookupPath(fallback, key) ?? key
  if (!params) return template
  return template.replace(/\{(\w+)\}/g, (match, name: string) =>
    Object.prototype.hasOwnProperty.call(params, name) ? String(params[name]) : match
  )
}

/**
 * Formats bilingual backend messages ("English / 中文") according to the active locale
 * while leaving single-language messages untouched.
 */
export function localizeBilingualMessage(raw: string): string {
  if (!raw || !raw.includes(' / ')) return raw
  const loc = localeState.value
  let prefix = ''
  let body = raw
  if (raw.startsWith('invalid configuration: ')) {
    prefix = loc === 'zh' ? '配置参数无效：' : 'Invalid configuration: '
    body = raw.slice('invalid configuration: '.length)
  }
  const clauses = body.split('; ').map((clause) => {
    const slashIdx = clause.indexOf(' / ')
    if (slashIdx < 0) return clause
    const left = clause.slice(0, slashIdx).trim()
    const right = clause.slice(slashIdx + 3).trim()
    if (!left || !right) return clause
    if (loc === 'en') return left
    const colonIdx = left.indexOf(': ')
    if (colonIdx > 0 && !right.startsWith(left.slice(0, colonIdx + 1))) {
      return `${left.slice(0, colonIdx)}: ${right}`
    }
    return right
  })
  return prefix + clauses.join(loc === 'zh' ? '；' : '; ')
}

export const elementPlusLocale = computed(() => (localeState.value === 'zh' ? zhCn : enUs))
export const isDarkTheme = computed(() => themeState.value === 'dark')

export function usePreferences() {
  return {
    locale: readonly(localeState),
    theme: readonly(themeState),
    isDark: isDarkTheme,
    elLocale: elementPlusLocale,
    t,
    setLocale,
    toggleLocale,
    setTheme,
    toggleTheme
  }
}
