import { summarizeResetCredits } from './host'
import { createSummaryCache } from '@subhub/plugin-ui'

// The reset count each account list row shows (CodexResetBadge), from POST
// /reset-credits/summary (createSummaryCache). The detail tab writes the count
// it reads live (setResetCount).

const counts = createSummaryCache((ids) => summarizeResetCredits(ids))

/** The cached count of an account; undefined when none is known. */
export const resetCount = (id: number) => counts.get(id)?.available_count

export function setResetCount(id: number, n: number) {
  counts.set(id, { available_count: n, updated_at: Math.floor(Date.now() / 1000) })
}

/** Asks for an account's count; the ids asked for in the same tick share one request. */
export const requestResetCount = (id: number) => counts.request(id)

/** Forgets every count. */
export const clearResetCounts = () => counts.clear()
