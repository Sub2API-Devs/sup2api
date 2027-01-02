import { watch, type Ref } from 'vue'
import type { ApiKey } from '@/api/types'
import { useListRefresh } from '@/composables/useListRefresh'

/** The usage summaries scan the usage logs: at most this often without being asked. */
const USAGE_INTERVAL_MS = 5 * 60_000

interface Options {
  list: { items: Ref<ApiKey[]>; loading: Ref<boolean>; reload: () => Promise<void> }
  /** Loads the usage summaries; left out when the caller may not read them. */
  loadUsage?: () => Promise<void>
  /** Whether a refresh would get in the way (an open editor, a running change). */
  paused: () => boolean
}

/**
 * Keeps the key list live. The timer reloads the list only (live counters,
 * quota used, last use); the usage summaries come along with refreshAll(),
 * and with the timer once they are 5 minutes old and a key was used since.
 */
export function useKeyRefresh({ list, loadUsage, paused }: Options) {
  let usageAt = 0
  /** The latest use of a listed key when the usage was loaded. */
  let usedAt = 0
  const lastUse = () => Math.max(0, ...list.items.value.map((k) => Date.parse(k.last_used_at ?? '') || 0))
  const noteUse = () => {
    usedAt = lastUse()
  }

  async function refreshUsage() {
    if (!loadUsage) return
    usageAt = Date.now()
    await loadUsage()
  }

  async function tick() {
    await list.reload()
    if (Date.now() - usageAt < USAGE_INTERVAL_MS || lastUse() <= usedAt) return
    noteUse()
    void refreshUsage()
  }
  const refresh = useListRefresh({ list, paused, tick, all: () => Promise.all([list.reload().then(noteUse), refreshUsage()]) })

  // The first usage is asked for together with the first list, whose uses it covers.
  watch(list.items, noteUse, { once: true, flush: 'sync' })
  void refreshUsage()

  return refresh
}
