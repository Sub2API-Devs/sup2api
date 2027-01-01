// Figures used against a cap (concurrency, RPM, TPM, sessions) and their
// colours, shared by every list that shows limits: accounts, API keys and users.
import type { RateLimited } from '@/api/types'
import { formatCompact } from '@/utils/format'

type LimitFigureKey = 'concurrency' | 'rpm' | 'tpm' | 'sessions'

/** One figure: what is used now (undefined = the counter was not reported) and the cap (0 = none). */
export interface LimitFigure {
  key: LimitFigureKey
  used: number | undefined
  limit: number
  /** Sessions only: the window they are counted in, seconds. */
  window?: number
}

export type UsageLevel = 'ok' | 'warning' | 'danger'

/** Level of a used share (1 = the cap): danger from `danger`, warning from `warning`. */
export function usageLevel(share: number, warning = 0.8, danger = 1): UsageLevel {
  if (share >= danger) return 'danger'
  return share >= warning ? 'warning' : 'ok'
}

/** Text colour of a figure at each level. */
export const LEVEL_TEXT: Record<UsageLevel, string> = {
  ok: 'text-fg',
  warning: 'text-warning-700 dark:text-warning-300',
  danger: 'text-danger-700 dark:text-danger-300'
}

/**
 * Colour of each figure, one hue apiece as new-api's channel RPM / TPM / SPM
 * tags: `bg` the pill, `fg` its text (and the figure's heading), `fill` its
 * used share under a cap. Literal classes: Tailwind scans this file.
 */
export const FIGURE_COLOR: Record<LimitFigureKey, { bg: string; fg: string; fill: string }> = {
  concurrency: { bg: 'bg-violet-50 dark:bg-violet-900/30', fg: 'text-violet-700 dark:text-violet-300', fill: 'bg-violet-500/20' },
  rpm: { bg: 'bg-rose-50 dark:bg-rose-900/30', fg: 'text-rose-700 dark:text-rose-300', fill: 'bg-rose-500/20' },
  tpm: { bg: 'bg-sky-50 dark:bg-sky-900/30', fg: 'text-sky-700 dark:text-sky-300', fill: 'bg-sky-500/20' },
  sessions: { bg: 'bg-emerald-50 dark:bg-emerald-900/30', fg: 'text-emerald-700 dark:text-emerald-300', fill: 'bg-emerald-500/20' }
}

/** Fill and ring of a pill near its cap; the background keeps the figure's own hue. */
export const NEAR_CAP: Record<Exclude<UsageLevel, 'ok'>, { fill: string; ring: string }> = {
  warning: { fill: 'bg-warning-500/30', ring: 'ring-1 ring-inset ring-warning-500/60' },
  danger: { fill: 'bg-danger-500/30', ring: 'ring-1 ring-inset ring-danger-500/60' }
}

const counted = (f: LimitFigure): f is LimitFigure & { used: number } => f.used !== undefined && f.limit > 0

/**
 * The concurrency, RPM and TPM of a key or user in list order, capped or not.
 * The server leaves `live` out when it cannot read the counters: the use is
 * then unknown, not 0.
 */
export const rateFigures = (x: RateLimited): LimitFigure[] => [
  { key: 'concurrency', used: x.live?.concurrency, limit: x.max_concurrency || 0 },
  { key: 'rpm', used: x.live?.rpm, limit: x.rpm_limit || 0 },
  { key: 'tpm', used: x.live?.tpm, limit: x.tpm_limit || 0 }
]

/** Whether any of the three rates is capped. */
export const rateLimited = (x: RateLimited | null | undefined) => !!(x?.max_concurrency || x?.rpm_limit || x?.tpm_limit)

/** Whole percent of max in use, rounded down: 100 only once it is reached. */
export const usedPercent = (used: number, max: number) => `${Math.floor((used / max) * 100 + 1e-9)}%`

/** Share of the cap in use, 0–1; 0 without a cap or a count. */
export const usedShare = (f: LimitFigure) => (counted(f) ? Math.min(f.used / f.limit, 1) : 0)

/** Tone of a capped figure: danger at the cap, warning from 80 %; 'none' without a cap or a count. */
export const figureTone = (f: LimitFigure): UsageLevel | 'none' => (counted(f) ? usageLevel(f.used / f.limit) : 'none')

/** "used/cap", or only the usage without a cap; '—' stands for a count that was not reported. */
export function formatLimitFigure(f: LimitFigure): string {
  const used = f.used === undefined ? '—' : formatCompact(f.used)
  return f.limit > 0 ? `${used}/${formatCompact(f.limit)}` : used
}
