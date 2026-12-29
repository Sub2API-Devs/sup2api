import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import * as hub from '@/api/hub'
import { makeAccount } from '@/testing/accounts'
import AccountEditDialog from './AccountEditDialog.vue'

describe('AccountEditDialog', () => {
  afterEach(() => vi.restoreAllMocks())

  it('neither offers nor submits an account status', async () => {
    const account = makeAccount({ status: 'auth_expired' })
    const update = vi.spyOn(hub, 'updateAccount').mockResolvedValue(account)
    const wrapper = mount(AccountEditDialog, {
      props: { visible: true, account },
      global: { plugins: [ElementPlus], stubs: { teleport: true, transition: true, ElSelect: true } }
    })
    await flushPromises()
    expect(wrapper.text()).toContain('账号名称')
    expect(wrapper.text()).not.toContain('账号状态')

    await wrapper.get('.el-dialog__footer .el-button--primary').trigger('click')
    await flushPromises()
    expect(update).toHaveBeenCalledTimes(1)
    expect(update.mock.calls[0][1]).toMatchObject({ name: account.name })
    expect(update.mock.calls[0][1]).not.toHaveProperty('status')
    wrapper.unmount()
  })
})
