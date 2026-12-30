import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ElMessage } from 'element-plus'
import { testProxy, updateAccount } from '@/api/hub'
import { makeAccount } from '@/testing/accounts'
import { dialogGlobal } from '@/testing/dialogs'
import AccountEditDialog from './AccountEditDialog.vue'

vi.mock('@/api/hub', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/api/hub')>()),
  testProxy: vi.fn(),
  updateAccount: vi.fn()
}))
enableAutoUnmount(afterEach)

const UUID = '550e8400-e29b-41d4-a716-446655440000'
const account = makeAccount({
  agent_id: 'legacy-agent',
  base_url: 'https://api.x.ai/v1',
  proxy_display: 'http://proxy:1',
  client_version: '9.9',
  client_identifier: 'own',
  user_agent: 'own/9.9'
})

async function openDialog() {
  const wrapper = mount(AccountEditDialog, {
    props: { visible: true, account },
    global: dialogGlobal
  })
  await flushPromises()
  const byId = (id: string) => wrapper.get(`[data-testid="${id}"]`)
  const input = (id: string) => (byId(id).element.tagName === 'INPUT' ? byId(id) : byId(id).get('input'))
  const save = async () => {
    await byId('btn-save-account').trigger('click')
    await flushPromises()
    return vi.mocked(updateAccount).mock.calls.at(-1)?.[1]
  }
  return { wrapper, byId, input, save }
}

describe('AccountEditDialog', () => {
  beforeEach(() => {
    vi.mocked(updateAccount).mockReset().mockResolvedValue()
    vi.spyOn(ElMessage, 'success').mockReturnValue(undefined as never)
    vi.spyOn(ElMessage, 'warning').mockReturnValue(undefined as never)
  })

  it('sends nothing that was not changed', async () => {
    const { save, wrapper } = await openDialog()
    await save()
    expect(updateAccount).not.toHaveBeenCalled()
    expect(wrapper.emitted('update:visible')).toEqual([[false]])
  })

  it('sends the changed name, agent id and one emptied identity field', async () => {
    const { input, save } = await openDialog()
    await input('edit-name').setValue(' new ')
    await input('agent-id').setValue(UUID)
    await input('identity-user_agent').setValue('')
    expect(await save()).toEqual({
      name: 'new',
      agent_id: UUID,
      client_version: '9.9',
      client_identifier: 'own',
      user_agent: ''
    })
  })

  it('clears the proxy and the identity with their flags', async () => {
    const { byId, wrapper, save } = await openDialog()
    await byId('edit-proxy-mode').findAll('input')[2].setValue(true)
    await wrapper.get('.cxh-identity-presets input').setValue(true)
    expect(await save()).toEqual({ clear_proxy: true, clear_client_identity: true })
  })

  it('asks for the address of a new proxy', async () => {
    const { byId, input, save } = await openDialog()
    await byId('edit-proxy-mode').findAll('input')[1].setValue(true)
    expect(await save()).toBeUndefined()
    expect(ElMessage.warning).toHaveBeenCalled()
    await input('edit-proxy-url').setValue('socks5://p:2')
    expect(await save()).toEqual({ proxy_url: 'socks5://p:2' })
  })

  it('tests the saved proxy, or the one typed in, but none that is about to go', async () => {
    vi.mocked(testProxy).mockResolvedValue({ ok: true, verdict: 'reachable', latency_ms: 12, helper: 'cli-1', status_code: 401 })
    const { byId, input, wrapper } = await openDialog()
    const tested = async () => {
      vi.mocked(testProxy).mockClear()
      await byId('proxy-test-button').trigger('click')
      await flushPromises()
      return vi.mocked(testProxy).mock.calls.map(([what]) => what)
    }
    expect(await tested()).toEqual([{ account_id: account.id }])
    expect(byId('proxy-test-result').text()).toContain('cli-1')
    const modes = byId('edit-proxy-mode').findAll('input')
    await modes[1].setValue(true)
    expect(wrapper.find('[data-testid="proxy-test-result"]').exists()).toBe(false)
    expect(await tested()).toEqual([])
    await input('edit-proxy-url').setValue(' socks5://p:2 ')
    expect(await tested()).toEqual([{ proxy_url: 'socks5://p:2' }])
    await modes[2].setValue(true)
    expect(await tested()).toEqual([])
  })

  it('does not save an invalid agent id', async () => {
    const { input, byId, wrapper } = await openDialog()
    await input('agent-id').setValue('nope')
    await flushPromises()
    expect(byId('btn-save-account').attributes('disabled')).toBeDefined()
    // Element Plus shows form errors with a short delay.
    await vi.waitFor(() => expect(wrapper.text()).toContain('合法的 UUID'))
  })
})
