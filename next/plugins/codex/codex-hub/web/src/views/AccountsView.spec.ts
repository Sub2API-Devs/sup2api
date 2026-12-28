import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, shallowMount } from '@vue/test-utils'
import { ElMessage, ElMessageBox } from 'element-plus'
import { getAuthToken, setAuthSession } from '@/api/client'
import type { GptAccount } from '@/api/types'
import AccountsTable from '@/components/AccountsTable.vue'
import AccountEditDialog from '@/components/AccountEditDialog.vue'
import { makeAccount } from '@/testing/accounts'
import AccountsView from './AccountsView.vue'

enableAutoUnmount(afterEach)

const account = makeAccount()
const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

describe('AccountsView', () => {
  let accountStatus: string

  beforeEach(() => {
    accountStatus = 'active'
    setAuthSession('s2h_live', { id: 1, username: 'root', role: 'admin' })
    for (const kind of ['success', 'warning', 'error'] as const) {
      vi.spyOn(ElMessage, kind).mockReturnValue(undefined as never)
    }
    vi.spyOn(ElMessageBox, 'confirm').mockResolvedValue('confirm' as never)
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = String(input)
      if (init?.method === 'POST') {
        accountStatus = 'auth_expired'
        return json(401, { error: { code: 'upstream_auth_rejected', message: 'refused / 令牌被拒绝' } })
      }
      if (url.includes('/overview')) return json(200, { data: {} })
      return json(200, { data: { items: [{ ...account, status: accountStatus }], total: 1 } })
    })
  })

  async function mountView() {
    const wrapper = shallowMount(AccountsView, { global: { renderStubDefaultSlot: true } })
    await flushPromises()
    return { wrapper, table: wrapper.getComponent(AccountsTable) }
  }

  it.each(['test', 'refresh-usage', 'consume-reset'] as const)(
    'shows the rejected token of %s, keeps the session and reloads the list',
    async (event) => {
      const { table } = await mountView()
      table.vm.$emit(event, account)
      await flushPromises()
      expect(ElMessage.error).toHaveBeenCalledWith('令牌被拒绝')
      expect(getAuthToken()).toBe('s2h_live')
      expect((table.props('accounts') as GptAccount[])[0].status).toBe('auth_expired')
    }
  )

  it('reports failures of a batch refresh instead of a plain success', async () => {
    const { wrapper } = await mountView()
    await wrapper.findAll('.cxh-header-actions > *')[1].trigger('click')
    await flushPromises()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.warning).toHaveBeenCalledWith('已刷新 0 个账号，1 个失败，请查看列表中的账号状态')
    expect(getAuthToken()).toBe('s2h_live')
  })

  it('names an account without email and name in confirmations and the edit title', async () => {
    const bare = makeAccount({ email: '', name: '', chatgpt_account_id: '' })
    const { table } = await mountView()
    for (const event of ['rotate-key', 'consume-reset', 'delete'] as const) {
      table.vm.$emit(event, bare)
      await flushPromises()
    }
    const bodies = vi.mocked(ElMessageBox.confirm).mock.calls.map(([body]) => String(body))
    expect(bodies).toHaveLength(3)
    for (const body of bodies) expect(body).toContain('#7 (未命名账号)')

    const dialog = shallowMount(AccountEditDialog, { props: { visible: true, account: bare } })
    expect(dialog.html()).toContain('#7 (未命名账号)')
  })
})
