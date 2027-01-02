import { afterEach, describe, expect, it } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { setAuthSession, setLocale } from '@/kit'
import { makeAccount } from '@/testing/accounts'
import AccountsTable from './AccountsTable.vue'

enableAutoUnmount(afterEach)

describe('AccountsTable', () => {
  it('shows the timezone in effect, also to viewers, who cannot open the edit dialog', async () => {
    setAuthSession('s2h_live', { id: 2, username: 'guest', role: 'viewer' })
    const account = makeAccount({ timezone: 'global', effective_timezone: 'Asia/Shanghai' })
    const wrapper = mount(AccountsTable, {
      props: { accounts: [account], busyMap: {}, readonly: true },
      global: { plugins: [ElementPlus] }
    })
    await flushPromises()
    expect(wrapper.get('.cxh-timezone-line').text()).toBe('时区: Asia/Shanghai')
    setLocale('en')
    await flushPromises()
    expect(wrapper.get('.cxh-timezone-line').text()).toBe('Timezone: Asia/Shanghai')
  })
})
