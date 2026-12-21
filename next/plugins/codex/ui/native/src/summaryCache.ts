import { shallowReactive } from 'vue'
import { MAX_ACCOUNT_BATCH } from '@sub2api/host'

// A per-account value the account list rows read from one of the plugin's
// cached summary routes (POST /reset-credits/summary, /subscription/summary).
// The rows asking in one tick are answered by one request per
// MAX_ACCOUNT_BATCH ids; the routes only read the plugin's cache, so the
// list's refreshes never reach OpenAI. An account the answer leaves out is
// forgotten; a failed request keeps what was shown (the next refresh asks again).
export function createSummaryCache<T>(fetch: (ids: number[]) => Promise<{ accounts: Record<string, T> }>) {
  const values = shallowReactive(new Map<number, T>())
  const pending = new Set<number>()
  let scheduled = false

  async function load(ids: number[]) {
    try {
      const { accounts } = await fetch(ids)
      for (const id of ids) {
        const v = accounts[String(id)]
        if (v !== undefined) values.set(id, v)
        else values.delete(id)
      }
    } catch {
      // Keep what was shown.
    }
  }

  async function flush() {
    const ids = [...pending]
    pending.clear()
    scheduled = false
    for (let i = 0; i < ids.length; i += MAX_ACCOUNT_BATCH) await load(ids.slice(i, i + MAX_ACCOUNT_BATCH))
  }

  return {
    /** The cached value of an account; undefined when none is known. */
    get: (id: number) => values.get(id),
    set: (id: number, v: T) => void values.set(id, v),
    /** Asks for an account's value; the ids asked for in the same tick share one request. */
    request(id: number) {
      pending.add(id)
      if (scheduled) return
      scheduled = true
      queueMicrotask(() => void flush())
    }
  }
}
