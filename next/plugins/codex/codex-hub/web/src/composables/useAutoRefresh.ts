import { onBeforeUnmount, onMounted, ref, watch } from 'vue'

export type RefreshIntervalSec = 0 | 10 | 30

const STORAGE_KEY = 'codex_hub_auto_refresh'

function readInitialInterval(): RefreshIntervalSec {
  try {
    const v = Number(localStorage.getItem(STORAGE_KEY))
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
    localStorage.setItem(STORAGE_KEY, String(val))
  } catch {
    // Ignore storage write failure
  }
})

export function useAutoRefreshState() {
  function triggerManualRefresh() {
    manualTick.value += 1
  }

  return {
    refreshIntervalSec,
    manualTick,
    triggerManualRefresh
  }
}

export function useAutoRefreshSubscription(callback: (silent: boolean) => void | Promise<void>) {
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
