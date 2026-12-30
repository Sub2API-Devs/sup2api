import { defineComponent } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createAutoRefresh } from './useAutoRefresh'

const { useAutoRefreshState, useAutoRefreshSubscription } = createAutoRefresh({ autoRefreshKey: 'x_auto_refresh' })

function mountSubscriber(listener: (silent: boolean) => void | Promise<void>) {
  const Harness = defineComponent({
    setup() {
      useAutoRefreshSubscription(listener)
      return () => null
    }
  })
  return mount(Harness)
}

describe('composables/useAutoRefresh', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    localStorage.clear()
    const { refreshIntervalSec } = useAutoRefreshState()
    refreshIntervalSec.value = 0
    Object.defineProperty(document, 'visibilityState', {
      configurable: true,
      get: () => 'visible'
    })
  })

  afterEach(() => {
    const { refreshIntervalSec } = useAutoRefreshState()
    refreshIntervalSec.value = 0
    vi.clearAllTimers()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('prevents overlapping refresh calls via per-listener inFlight mutex when a tick exceeds 10s', async () => {
    const { refreshIntervalSec, triggerManualRefresh } = useAutoRefreshState()
    refreshIntervalSec.value = 10

    let finishFirstTick: (() => void) | undefined
    let callCount = 0
    const listener = vi.fn((silent: boolean): Promise<void> => {
      callCount += 1
      if (callCount === 1) {
        expect(silent).toBe(true)
        return new Promise<void>((resolve) => {
          finishFirstTick = resolve
        })
      }
      return Promise.resolve()
    })

    const wrapper = mountSubscriber(listener)

    // t = 10s: first auto-refresh starts and stays in flight for 25s
    vi.advanceTimersByTime(10_000)
    expect(listener).toHaveBeenCalledTimes(1)

    // t = 20s & t = 30s: overlapping interval ticks + manual refresh must be skipped
    vi.advanceTimersByTime(10_000)
    vi.advanceTimersByTime(10_000)
    triggerManualRefresh()
    await flushPromises()
    expect(listener).toHaveBeenCalledTimes(1)

    // First refresh finally settles -> mutex releases in finally
    finishFirstTick?.()
    await flushPromises()

    // Next 10s tick runs normally
    vi.advanceTimersByTime(10_000)
    await flushPromises()
    expect(listener).toHaveBeenCalledTimes(2)

    wrapper.unmount()
    expect(vi.getTimerCount()).toBe(0)
  })

  it('releases inFlight mutex in finally even if a refresh callback rejects', async () => {
    const { refreshIntervalSec } = useAutoRefreshState()
    refreshIntervalSec.value = 10

    const listener = vi
      .fn<(silent: boolean) => Promise<void>>()
      .mockRejectedValueOnce(new Error('transient upstream timeout'))
      .mockResolvedValueOnce()

    const wrapper = mountSubscriber(listener)

    vi.advanceTimersByTime(10_000)
    await flushPromises()
    expect(listener).toHaveBeenCalledTimes(1)

    vi.advanceTimersByTime(10_000)
    await flushPromises()
    expect(listener).toHaveBeenCalledTimes(2)

    wrapper.unmount()
  })

  it('remembers the interval under its own key', async () => {
    useAutoRefreshState().refreshIntervalSec.value = 30
    await flushPromises()
    expect(localStorage.getItem('x_auto_refresh')).toBe('30')
    expect(createAutoRefresh({ autoRefreshKey: 'x_auto_refresh' }).useAutoRefreshState().refreshIntervalSec.value).toBe(30)
    expect(createAutoRefresh({ autoRefreshKey: 'y_auto_refresh' }).useAutoRefreshState().refreshIntervalSec.value).toBe(0)
  })

  it('skips background ticks while document is hidden and triggers silent=false on manual refresh', async () => {
    const { refreshIntervalSec, triggerManualRefresh } = useAutoRefreshState()
    refreshIntervalSec.value = 10

    Object.defineProperty(document, 'visibilityState', {
      configurable: true,
      get: () => 'hidden'
    })

    const listener = vi.fn()
    const wrapper = mountSubscriber(listener)

    vi.advanceTimersByTime(20_000)
    expect(listener).not.toHaveBeenCalled()

    triggerManualRefresh()
    await flushPromises()
    expect(listener).toHaveBeenCalledTimes(1)
    expect(listener).toHaveBeenCalledWith(false)

    wrapper.unmount()
  })
})
