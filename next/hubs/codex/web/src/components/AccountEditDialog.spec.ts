import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElInputNumber, ElMessage } from 'element-plus'
import * as hub from '@/api/hub'
import { makeAccount } from '@/testing/accounts'
import AccountEditDialog from './AccountEditDialog.vue'

enableAutoUnmount(afterEach)

describe('AccountEditDialog', () => {
  const account = makeAccount({
    status: 'auth_expired',
    originator: 'custom',
    user_agent: 'custom/1.0',
    auto_reset_mode: 'on',
    auto_reset_threshold_dir: 'gte',
    auto_reset_days: 3
  })
  let update: MockInstance<typeof hub.updateAccount>

  beforeEach(() => {
    vi.spyOn(ElMessage, 'success').mockReturnValue(undefined as never)
    update = vi.spyOn(hub, 'updateAccount').mockResolvedValue(account)
  })

  async function open() {
    const wrapper = mount(AccountEditDialog, {
      props: { visible: true, account },
      global: { plugins: [ElementPlus], stubs: { teleport: true, transition: true, ElSelect: true } }
    })
    await flushPromises()
    const save = async () => {
      await wrapper.get('.el-dialog__footer .el-button--primary').trigger('click')
      await flushPromises()
      return update.mock.calls.map(([, payload]) => payload)
    }
    return { wrapper, save }
  }

  it('offers no account status and sends nothing that was not changed', async () => {
    const { wrapper, save } = await open()
    expect(wrapper.text()).toContain('账号名称')
    expect(wrapper.text()).not.toContain('账号状态')
    expect(await save()).toEqual([])
    expect(wrapper.emitted('saved')).toHaveLength(1)
    expect(wrapper.emitted('update:visible')).toEqual([[false]])
  })

  it('sends the changed name only', async () => {
    const { wrapper, save } = await open()
    await wrapper.get('.el-dialog__body input').setValue(' renamed ')
    expect(await save()).toEqual([{ name: 'renamed' }])
  })

  it('sends both parts of a changed client identity and null for a cleared override', async () => {
    const { wrapper, save } = await open()
    await wrapper.findAll('.cxh-custom-item input')[1].setValue('custom/2.0')
    wrapper.getComponent(ElInputNumber).vm.$emit('update:modelValue', undefined)
    expect(await save()).toEqual([{ originator: 'custom', user_agent: 'custom/2.0', auto_reset_days: null }])
  })

  it('removes the proxy on request', async () => {
    const { wrapper, save } = await open()
    await wrapper.get('input[type="radio"][value="clear"]').setValue(true)
    expect(await save()).toEqual([{ proxy_url: '' }])
  })
})
