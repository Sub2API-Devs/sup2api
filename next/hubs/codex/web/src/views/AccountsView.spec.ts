import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, shallowMount } from '@vue/test-utils'
import { ElDialog, ElInput, ElMessage, ElMessageBox } from 'element-plus'
import { AccountKeyResultBox } from '@subhub/web-kit'
import { getAuthToken, setAuthSession } from '@/kit'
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
    const wrapper = shallowMount(AccountsView, { global: { components: { ElDialog, ElInput }, renderStubDefaultSlot: true } })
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

  it('filters by the search text only once it is submitted', async () => {
    const { wrapper, table } = await mountView()
    const searches = () => vi.mocked(fetch).mock.calls.map(([url]) => String(url)).filter((url) => url.includes('search='))
    wrapper.getComponent(ElInput).vm.$emit('update:modelValue', 'half a na')
    table.vm.$emit('refresh-usage', account) // reloads the list
    await flushPromises()
    expect(searches()).toEqual([])
    await wrapper.get('[data-testid="btn-search"]').trigger('click')
    await flushPromises()
    expect(searches()).toHaveLength(1)
  })

  it('refreshes at most five accounts at a time', async () => {
    const answers: (() => void)[] = []
    vi.mocked(fetch).mockImplementation((input, init) => {
      if (init?.method === 'POST') return new Promise((resolve) => answers.push(() => resolve(json(200, { data: {} }))))
      if (String(input).includes('/overview')) return Promise.resolve(json(200, { data: {} }))
      return Promise.resolve(json(200, { data: { items: Array.from({ length: 7 }, (_, i) => ({ ...account, id: i + 1 })), total: 7 } }))
    })
    const { wrapper } = await mountView()
    await wrapper.findAll('.cxh-header-actions > *')[1].trigger('click')
    expect(answers).toHaveLength(5)
    answers[0]()
    await flushPromises()
    expect(answers).toHaveLength(6)
    for (let i = 1; i < 7; i += 1) {
      answers[i]()
      await flushPromises()
    }
    expect(ElMessage.success).toHaveBeenCalledWith('已完成 7 个账号状态与配额刷新')
  })

  it('forgets a rotated key when its dialog is closed with the X', async () => {
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      if (init?.method === 'POST') return json(200, { data: { account_api_key: 'cxh_ak_only_once' } })
      return json(200, { data: String(input).includes('/overview') ? {} : { items: [account], total: 1 } })
    })
    const { wrapper, table } = await mountView()
    table.vm.$emit('rotate-key', account)
    await flushPromises()
    const box = () => wrapper.getComponent(AccountKeyResultBox).props('accountApiKey')
    expect(box()).toBe('cxh_ak_only_once')
    wrapper.findAllComponents(ElDialog).at(-1)!.vm.$emit('update:modelValue', false)
    await flushPromises()
    expect(box()).toBe('')
  })
})
