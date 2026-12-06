import { afterEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, h, nextTick, ref, type Ref } from 'vue'
import { mount } from '@vue/test-utils'
import { usePanelHeight } from './usePanelHeight'

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('the height of an open panel', () => {
  it('measures the panel shown, follows it as it resizes, and stops when unmounted', async () => {
    const observer = { observe: vi.fn(), unobserve: vi.fn(), disconnect: vi.fn() }
    let resized = () => {}
    vi.stubGlobal('ResizeObserver', vi.fn(function (this: unknown, cb: () => void) {
      resized = cb
      return observer
    }))
    vi.spyOn(HTMLElement.prototype, 'offsetHeight', 'get').mockReturnValue(120)
    const box = ref<HTMLElement[]>([])
    const got: { height?: Ref<number> } = {}
    const w = mount(defineComponent({ setup: () => { got.height = usePanelHeight(box); return () => h('div') } }))
    const height = () => got.height!.value
    const panel = document.createElement('div')
    // Vue changes a v-for ref list in place.
    box.value.push(panel)
    await nextTick()
    expect([observer.observe.mock.calls, height()]).toEqual([[[panel]], 120])
    vi.spyOn(HTMLElement.prototype, 'offsetHeight', 'get').mockReturnValue(80)
    resized()
    expect(height()).toBe(80)
    box.value.splice(0)
    await nextTick()
    expect([observer.unobserve.mock.calls, height()]).toEqual([[[panel]], 0])
    w.unmount()
    expect(observer.disconnect).toHaveBeenCalledOnce()
  })
})
