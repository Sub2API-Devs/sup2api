import type { RateLive, UsageOverview } from '@/api/types'
import { formatTokens, num } from '@/components/stats/stats'
import { formatNumber } from '@/utils/format'

type Translate = (key: string, named: Record<string, unknown>) => string

/** The texts of a dashboard's throughput card. */
export interface ThroughputFigures {
  value: string
  sub: string
  sub2?: string
}

/**
 * Throughput of an overview: the last minute and the requests in flight when
 * they are live (the overview's counters unless given newer ones), else the
 * average of the last 5 minutes.
 */
export function throughputFigures(overview: UsageOverview | null, t: Translate, live: RateLive | null | undefined = overview?.live): ThroughputFigures {
  if (live) {
    return {
      value: t('dashboard.user.rpm', { n: formatNumber(live.rpm) }),
      sub: t('dashboard.user.liveTpm', { n: formatTokens(live.tpm) }),
      sub2: t('dashboard.user.liveConcurrency', { n: formatNumber(live.concurrency) })
    }
  }
  return {
    value: t('dashboard.user.rpm', { n: formatNumber(num(overview?.last_5m.requests) / 5, 1) }),
    sub: t('dashboard.user.tpm', { n: formatTokens(num(overview?.last_5m.tokens) / 5) })
  }
}
