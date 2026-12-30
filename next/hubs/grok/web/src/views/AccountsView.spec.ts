import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, shallowMount } from '@vue/test-utils'
import { ElInput, ElMessage, ElMessageBox } from 'element-plus'
import { getAuthToken, setAuthSession } from '@/kit'
import AccountsTable from '@/components/AccountsTable.vue'
import { makeAccount } from '@/testing/accounts'
import AccountsView from './AccountsView.vue'

enableAutoUnmount(afterEach)

const account = makeAccount()
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status })

describe('AccountsView', () => {
  let rejected: boolean

  beforeEach(() => {
    rejected = true
    setAuthSession('s2h_live', { id: 1, username: 'root', role: 'admin' })
    for (const kind of ['success', 'warning', 'error'] as const) {
      vi.spyOn(ElMessage, kind).mockReturnValue(undefined as never)
    }
    vi.spyOn(ElMessageBox, 'confirm').mockResolvedValue('confirm' as never)
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = String(input)
      if (init?.method && init.method !== 'GET') {
        if (rejected) return json(401, { error: { code: 'upstream_auth_rejected', message: 'refused / 令牌被拒绝' } })
        return json(200, { data: { ok: true, latency_ms: 12, response_model: 'grok-4.6', output_text: 'OK', account_api_key: 'gkh_ak_full' } })
      }
      if (url.includes('/overview')) return json(200, { data: {} })
      return json(200, { data: { items: [account], total: 1 } })
    })
  })

  async function mountView() {
    const wrapper = shallowMount(AccountsView, { global: { components: { ElInput }, renderStubDefaultSlot: true } })
    await flushPromises()
    return { wrapper, table: wrapper.getComponent(AccountsTable) }
  }
  const requests = (method: string) =>
    vi.mocked(fetch).mock.calls.filter(([, init]) => (init?.method ?? 'GET') === method).map(([url]) => String(url))

  it.each(['test', 'refresh-usage'])('shows the rejected token of %s, keeps the session and reloads', async (event) => {
    const { table } = await mountView()
    const before = requests('GET').length
    table.vm.$emit(event, account)
    await flushPromises()
    expect(ElMessage.error).toHaveBeenCalledWith('令牌被拒绝')
    expect(getAuthToken()).toBe('s2h_live')
    expect(requests('GET').length).toBeGreaterThan(before)
  })

  it('filters by the search text only once it is submitted', async () => {
    rejected = false
    const { wrapper, table } = await mountView()
    const search = wrapper.getComponent(ElInput)
    const searches = () => requests('GET').filter((url) => url.includes('search='))
    search.vm.$emit('update:modelValue', 'ops')
    table.vm.$emit('refresh-usage', account) // reloads the list
    await flushPromises()
    expect(searches()).toEqual([])
    await wrapper.get('[data-testid="btn-search"]').trigger('click')
    await flushPromises()
    expect(searches()).toHaveLength(1)
    expect(searches()[0]).toContain('search=ops')
  })

  it('asks for the monthly bill only when told to', async () => {
    rejected = false
    const { table } = await mountView()
    table.vm.$emit('refresh-usage', account)
    await flushPromises()
    table.vm.$emit('monthly-bill', account)
    await flushPromises()
    expect(requests('POST').map((url) => url.replace(/^.*(?=\/api\/)/, ''))).toEqual([
      '/api/v1/accounts/7/refresh-usage',
      '/api/v1/accounts/7/refresh-usage?include_monthly=true'
    ])
  })

  it('reports the result of a quick test', async () => {
    rejected = false
    const { table } = await mountView()
    table.vm.$emit('test', account)
    await flushPromises()
    expect(ElMessage.success).toHaveBeenCalledWith('账号 #7 测活正常：grok-4.6 · 12 ms · OK')
  })

  it('reports failures of a batch refresh instead of a plain success', async () => {
    const { wrapper } = await mountView()
    await wrapper.get('[data-testid="btn-batch-refresh"]').trigger('click')
    await flushPromises()
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(ElMessage.warning).toHaveBeenCalledWith('已刷新 0 个账号，1 个失败，请查看列表中的账号状态')
  })

  it('rotates and deletes only after a confirmation', async () => {
    rejected = false
    vi.mocked(ElMessageBox.confirm).mockRejectedValue('cancel')
    const { table } = await mountView()
    table.vm.$emit('rotate-key', account)
    table.vm.$emit('delete', account)
    await flushPromises()
    expect([...requests('POST'), ...requests('DELETE')]).toEqual([])

    vi.mocked(ElMessageBox.confirm).mockResolvedValue('confirm' as never)
    table.vm.$emit('rotate-key', account)
    table.vm.$emit('delete', account)
    await flushPromises()
    expect(requests('POST')).toEqual(['/api/v1/accounts/7/rotate-key'])
    expect(requests('DELETE')).toEqual(['/api/v1/accounts/7'])
  })
})
