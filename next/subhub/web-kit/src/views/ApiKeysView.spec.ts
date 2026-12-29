import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElDialog, ElMessage } from 'element-plus'
import { kit } from '../testing/kit'
import ApiKeysView from './ApiKeysView.vue'

enableAutoUnmount(afterEach)

const SECRET = 'cxh_adm_only_shown_once'

async function openView() {
  const wrapper = mount(ApiKeysView, {
    global: { plugins: [ElementPlus, kit], stubs: { teleport: true, transition: true } }
  })
  await flushPromises()
  return wrapper
}

describe('ApiKeysView', () => {
  let listFails = false

  beforeEach(() => {
    listFails = false
    for (const kind of ['success', 'error'] as const) vi.spyOn(ElMessage, kind).mockReturnValue(undefined as never)
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (_url, init) => {
      if (init?.method === 'POST') return new Response(JSON.stringify({ data: { id: 1, name: 'n', api_key: SECRET } }))
      if (listFails) return new Response('{}', { status: 502 })
      return new Response(JSON.stringify({ data: { items: [{ id: 1, name: 'node-1', key_prefix: 'cxh_adm_on' }] } }))
    })
  })
  afterEach(() => {
    kit.autoRefresh.useAutoRefreshState().refreshIntervalSec.value = 0
    vi.useRealTimers()
  })

  it('reports a failed reload only when the user asked for it', async () => {
    vi.useFakeTimers()
    const { refreshIntervalSec, triggerManualRefresh } = kit.autoRefresh.useAutoRefreshState()
    refreshIntervalSec.value = 10
    const wrapper = await openView()
    listFails = true
    await vi.advanceTimersByTimeAsync(10_000)
    expect(fetch).toHaveBeenCalledTimes(2)
    expect(ElMessage.error).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('node-1')
    triggerManualRefresh()
    await flushPromises()
    expect(ElMessage.error).toHaveBeenCalledTimes(1)
  })

  it('forgets a new key when its dialog is closed with the X', async () => {
    const wrapper = await openView()
    await wrapper.get('.cxh-page-header button').trigger('click')
    await wrapper.get('.el-dialog input').setValue('node-2')
    await wrapper.get('.el-dialog__footer .el-button--primary').trigger('click')
    await flushPromises()
    expect(wrapper.html()).toContain(SECRET)
    const dialog = wrapper.getComponent(ElDialog)
    expect(dialog.props('closeOnClickModal')).toBe(false)
    dialog.vm.$emit('update:modelValue', false)
    await flushPromises()
    expect(wrapper.html()).not.toContain(SECRET)
  })
})
