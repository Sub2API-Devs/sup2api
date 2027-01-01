import { computed, ref, type Ref } from 'vue'
import { useAutoRefresh } from '@sub2api/ui'

interface Options {
  list: { loading: Ref<boolean>; reload: () => Promise<void> }
  /** Whether a refresh would get in the way (an open dialog, a running change). */
  paused: () => boolean
  /** What the timer runs; the list's reload by default. */
  tick?: () => Promise<void>
  /** What the refresh button runs; the list's reload by default. */
  all?: () => Promise<unknown>
}

/** Keeps a list live: a timer (10 s by default) and a refresh button, neither dimming the rows already shown. */
export function useListRefresh({ list, paused, tick = list.reload, all = list.reload }: Options) {
  const seconds = ref(10)
  const manual = ref(false)
  const auto = useAutoRefresh(tick, () => seconds.value * 1000, { enabled: () => !paused() })

  async function refreshAll() {
    if (manual.value) return
    manual.value = true
    try {
      await all()
    } finally {
      manual.value = false
    }
  }

  /** A load to show on the table: refreshes keep the rows as they are, or the table would flash every 10 s. */
  const loading = computed(() => list.loading.value && !auto.running.value && !manual.value)
  return { seconds, manual, loading, refreshAll }
}
