/** Readers for the untyped answers of a Hub: a missing or wrong value becomes the fallback instead of a crash. */
export type RawRecord = Record<string, unknown>
export type Timestamp = string | number | null

export const asRecord = (v: unknown): RawRecord => (v && typeof v === 'object' ? (v as RawRecord) : {})
export const asList = (v: unknown): unknown[] => (Array.isArray(v) ? v : [])

export const str = (v: unknown, fallback = ''): string => (typeof v === 'string' ? v : fallback)

/** A number, also one written as text; null when there is none. */
export function nullableNum(v: unknown): number | null {
  if (typeof v !== 'number' && (typeof v !== 'string' || !v.trim())) return null
  const n = Number(v)
  return Number.isFinite(n) ? n : null
}
export const num = (v: unknown, fallback = 0): number => nullableNum(v) ?? fallback
export const optionalNum = (v: unknown): number | undefined => nullableNum(v) ?? undefined

/** A time as the Hub wrote it (ISO text or Unix time); null when there is none. */
export function timestamp(v: unknown): Timestamp {
  if (typeof v === 'string') return v.trim() || null
  return typeof v === 'number' && Number.isFinite(v) && v > 0 ? v : null
}
