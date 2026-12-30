import { ElMessage } from 'element-plus'
import type { Preferences } from '../composables/createPreferences'

/** The colours of an Element Plus tag or button. */
export type TagType = 'primary' | 'success' | 'warning' | 'danger' | 'info'

export function parseTimestampMs(raw?: string | number | null): number | null {
  if (raw === null || raw === undefined || raw === '') return null
  if (typeof raw === 'number') {
    if (!Number.isFinite(raw) || raw <= 0) return null
    return raw > 1e12 ? raw : raw * 1000
  }
  const trimmed = raw.trim()
  if (!trimmed) return null
  if (/^\d+$/.test(trimmed)) {
    const n = Number(trimmed)
    return n > 1e12 ? n : n * 1000
  }
  const ms = Date.parse(trimmed)
  return Number.isFinite(ms) ? ms : null
}

export function formatDateTime(raw?: string | number | null): string {
  const ms = parseTimestampMs(raw)
  if (!ms) return '—'
  const d = new Date(ms)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

export function formatDateShort(raw?: string | number | null): string {
  const ms = parseTimestampMs(raw)
  if (!ms) return ''
  const d = new Date(ms)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
}

/** Time left until a moment, e.g. "2d 4h"; '' when the moment is unknown and passedText once it is over. */
export function formatCountdown(raw: string | number | null | undefined, passedText: string): string {
  const ms = parseTimestampMs(raw)
  if (!ms) return ''
  const left = ms - Date.now()
  if (left <= 0) return passedText
  const minutes = Math.floor(left / 60_000)
  const days = Math.floor(minutes / 1440)
  const hours = Math.floor((minutes % 1440) / 60)
  if (days > 0) return `${days}d ${hours}h`
  return hours > 0 ? `${hours}h ${minutes % 60}m` : `${Math.max(1, minutes)}m`
}

/** 65 -> "1:05". */
export function formatSecondsClock(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds))
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`
}

/** "team_plus" -> "Team Plus", for plan names a Hub has no label for. */
export function titleCase(raw: string): string {
  return raw
    .trim()
    .toLowerCase()
    .split(/[_\-\s]+/)
    .filter(Boolean)
    .map((s) => s.charAt(0).toUpperCase() + s.slice(1))
    .join(' ')
}

export type KeyTools = ReturnType<typeof createKeyTools>

/** Display and clipboard helpers for keys, in the console's language. */
export function createKeyTools(preferences: Pick<Preferences, 't'>) {
  function maskApiKey(fullKey?: string | null, prefix?: string | null): string {
    const p = (prefix ?? '').trim()
    const k = (fullKey ?? '').trim()
    if (k) {
      if (k.length <= 18) return k
      return `${k.slice(0, 13)}••••${k.slice(-4)}`
    }
    if (p) {
      return p.endsWith('...') || p.includes('•') ? p : `${p}••••`
    }
    return preferences.t('common.unissued')
  }

  async function copyToClipboard(
    text: string,
    label = preferences.t('common.defaultContentLabel')
  ): Promise<boolean> {
    const val = text.trim()
    if (!val) {
      ElMessage.warning(preferences.t('common.copyEmpty', { label }))
      return false
    }
    try {
      if (navigator.clipboard && window.isSecureContext) {
        await navigator.clipboard.writeText(val)
        ElMessage.success(preferences.t('common.copied', { label }))
        return true
      }
    } catch {
      // Fall back to execCommand below
    }

    try {
      const ta = document.createElement('textarea')
      ta.value = val
      ta.style.position = 'fixed'
      ta.style.top = '-9999px'
      ta.style.opacity = '0'
      document.body.appendChild(ta)
      ta.focus()
      ta.select()
      const ok = document.execCommand('copy')
      document.body.removeChild(ta)
      if (ok) {
        ElMessage.success(preferences.t('common.copied', { label }))
        return true
      }
    } catch {
      // Fall through
    }
    ElMessage.error(preferences.t('common.copyFailed', { label }))
    return false
  }

  return { maskApiKey, copyToClipboard }
}
