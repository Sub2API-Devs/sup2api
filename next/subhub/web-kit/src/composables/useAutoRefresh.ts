import { onBeforeUnmount, onMounted, ref, watch, type Ref } from 'vue'

export type RefreshIntervalSec = 0 | 10 | 30

export interface AutoRefresh {
  /** The chosen interval and the button behind it, for the page frame. */
  useAutoRefreshState: () => {
    refreshIntervalSec: Ref<RefreshIntervalSec>
    manualTick: Ref<number>
    triggerManualRefresh: () => void
  }
  /**
   * Calls back on every interval tick (silent = true) and on a manual refresh (silent = false) while the component is
   * mounted. Calls never overlap; ticks pause while the page is hidden.
   */
  useAutoRefreshSubscription: (callback: (silent: boolean) => void | Promise<void>) => void
}

/** Creates the auto refresh state of one console, remembered under autoRefreshKey. Create it once, at module level. */
export function createAutoRefresh({ autoRefreshKey }: { autoRefreshKey: string }): AutoRefresh {
  function readInitialInterval(): RefreshIntervalSec {
    try {
      const v = Number(localStorage.getItem(autoRefreshKey))
      if (v === 10 || v === 30) return v
    } catch {
      // Ignore storage read failure
    }
    return 0
  }

  const refreshIntervalSec = ref<RefreshIntervalSec>(readInitialInterval())
  const manualTick = ref(0)

  watch(refreshIntervalSec, (val) => {
    try {
      localStorage.setItem(autoRefreshKey, String(val))
    } catch {
      // Ignore storage write failure
    }
  })

  function useAutoRefreshState() {
    function triggerManualRefresh() {
      manualTick.value += 1
    }

    return { refreshIntervalSec, manualTick, triggerManualRefresh }
  }

  function useAutoRefreshSubscription(callback: (silent: boolean) => void | Promise<void>) {
    let timer: ReturnType<typeof setInterval> | null = null
    let inFlight = false

    async function runTick(silent: boolean): Promise<void> {
      if (inFlight) return
      inFlight = true
      try {
        await callback(silent)
      } catch {
        // Errors are surfaced by apiRequest / caller; release mutex in finally.
      } finally {
        inFlight = false
      }
    }

    function clearTimer() {
      if (timer !== null) {
        clearInterval(timer)
        timer = null
      }
    }

    function setupTimer(sec: RefreshIntervalSec) {
      clearTimer()
      if (sec > 0) {
        timer = setInterval(() => {
          if (document.visibilityState !== 'hidden') {
            void runTick(true)
          }
        }, sec * 1000)
      }
    }

    const stopIntervalWatch = watch(refreshIntervalSec, (sec) => {
      setupTimer(sec)
    })

    const stopManualWatch = watch(manualTick, () => {
      void runTick(false)
    })

    onMounted(() => {
      setupTimer(refreshIntervalSec.value)
    })

    onBeforeUnmount(() => {
      clearTimer()
      stopIntervalWatch()
      stopManualWatch()
    })
  }

  return { useAutoRefreshState, useAutoRefreshSubscription }
}
