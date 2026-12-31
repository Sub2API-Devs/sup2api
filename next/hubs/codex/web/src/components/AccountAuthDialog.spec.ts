import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElDialog, ElMessage } from 'element-plus'
import { apiRequest, kit, testProxy } from '@/kit'
import type { GptAccount } from '@/api/types'
import { makeAccount } from '@/testing/accounts'
import AccountAuthDialog from './AccountAuthDialog.vue'

vi.mock('@/kit', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/kit')>()),
  apiRequest: vi.fn(),
  testProxy: vi.fn()
}))
enableAutoUnmount(afterEach)

const mockedRequest = vi.mocked(apiRequest)
const customAccount = makeAccount({ originator: 'custom', user_agent: 'custom/1.0' })

async function openDialog(reauthAccount: GptAccount | null) {
  const wrapper = mount(AccountAuthDialog, {
    props: { visible: false, reauthAccount },
    global: { plugins: [ElementPlus, kit], stubs: { teleport: true, transition: true } }
  })
  await wrapper.setProps({ visible: true })
  await flushPromises()
  return wrapper
}

type Dialog = Awaited<ReturnType<typeof openDialog>>
const followGlobal = (dialog: Dialog) => dialog.findAll('.cxh-preset-radios input')[0].setValue(true)
const openTab = (dialog: Dialog, index: number) => dialog.findAll('.el-tabs__item')[index].trigger('click')
const bodyOf = (path: string) =>
  mockedRequest.mock.calls.filter(([url]) => url === path).at(-1)?.[1]?.body as Record<string, unknown>

async function submitOAuth(dialog: Dialog) {
  await dialog.get('#pane-oauth .cxh-action-bar button').trigger('click')
  await flushPromises()
  await dialog.get('#pane-oauth .cxh-oauth-flow-box textarea').setValue('http://127.0.0.1:1455/auth/callback?code=c')
  await dialog.get('#pane-oauth .cxh-complete-bar button').trigger('click')
}

async function submitDevice(dialog: Dialog) {
  await openTab(dialog, 1)
  await dialog.get('#pane-device .cxh-action-bar button').trigger('click')
  await vi.advanceTimersByTimeAsync(5_000)
}

async function submitImport(dialog: Dialog) {
  await openTab(dialog, 2)
  await dialog.findAll('#pane-import .cxh-token-fields input')[0].setValue('at')
  await dialog.get('#pane-import .cxh-submit-bar button').trigger('click')
}

const FLOWS = [
  ['oauth', submitOAuth, ['/api/v1/oauth/codex/start', '/api/v1/oauth/codex/exchange']],
  ['device', submitDevice, ['/api/v1/oauth/device/start', '/api/v1/oauth/device/poll']],
  ['import', submitImport, ['/api/v1/accounts/import']]
] as const

describe('AccountAuthDialog', () => {
  it('tests the proxy typed in, else the saved one of the account', async () => {
    vi.mocked(testProxy).mockResolvedValue({ ok: false, verdict: 'proxy_error', latency_ms: 5 })
    const fresh = await openDialog(null)
    const button = (dialog: Dialog) => dialog.get('[data-testid="proxy-test-button"]')
    expect(button(fresh).attributes('disabled')).toBeDefined()
    await fresh.findAll('.cxh-auth-common-form input')[1].setValue(' http://h:1 ')
    await button(fresh).trigger('click')
    expect(testProxy).toHaveBeenLastCalledWith({ proxy_url: 'http://h:1' })
    const again = await openDialog(makeAccount({ proxy_display: 'http://u***@h:1' }))
    await button(again).trigger('click')
    expect(testProxy).toHaveBeenLastCalledWith({ account_id: 7 })
  })

  beforeEach(() => {
    vi.useFakeTimers()
    vi.spyOn(ElMessage, 'success').mockReturnValue(undefined as never)
    mockedRequest.mockReset()
    mockedRequest.mockResolvedValue({
      session_id: 's',
      authorize_url: 'https://auth.test/',
      verification_url: 'https://auth.test/device',
      user_code: 'ABCD-1234',
      interval: 2,
      expires_in: 600,
      status: 'pending'
    })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it.each(FLOWS)('clears the saved identity on a %s re-authorization that follows global', async (_n, submit, paths) => {
    const dialog = await openDialog(customAccount)
    await followGlobal(dialog)
    await submit(dialog)
    await flushPromises()
    for (const path of paths) {
      expect(bodyOf(path), path).toMatchObject({ account_id: 7, originator: '', clear_client_identity: true })
    }
  })

  it.each(FLOWS)('sends no clear flag for a kept identity or a new account via %s', async (_n, submit, paths) => {
    for (const account of [customAccount, null]) {
      await submit(await openDialog(account))
      await flushPromises()
      for (const path of paths) expect(bodyOf(path), path).not.toHaveProperty('clear_client_identity')
    }
  })

  it('is not closed by a click beside it and forgets the issued key once closed', async () => {
    mockedRequest.mockResolvedValue({ account: { id: 8 }, account_api_key: 'cxh_ak_issued' })
    const dialog = await openDialog(null)
    await submitImport(dialog)
    await flushPromises()
    expect(dialog.html()).toContain('cxh_ak_issued')
    expect(dialog.getComponent(ElDialog).props('closeOnClickModal')).toBe(false)
    await dialog.setProps({ visible: false })
    expect(dialog.html()).not.toContain('cxh_ak_issued')
  })

  it('keeps polling the shown device code while another tab is open', async () => {
    const dialog = await openDialog(null)
    await submitDevice(dialog)
    const polls = () => mockedRequest.mock.calls.filter(([url]) => url.endsWith('/poll')).length
    const before = polls()
    await openTab(dialog, 0)
    await vi.advanceTimersByTimeAsync(5_000)
    await openTab(dialog, 1)
    await vi.advanceTimersByTimeAsync(5_000)

    expect(dialog.get('.cxh-user-code').text()).toBe('ABCD-1234')
    expect(dialog.find('.cxh-poll-status.is-waiting').exists()).toBe(true)
    expect(polls()).toBeGreaterThan(before + 2)
  })

  it.each(FLOWS)('forwards explicit telemetry_mode override via %s', async (_n, submit, paths) => {
    const dialog = await openDialog(null)
    await dialog.get('input[type="radio"][value="off"]').setValue(true)
    await submit(dialog)
    await flushPromises()
    for (const path of paths) {
      expect(bodyOf(path), path).toMatchObject({ telemetry_mode: 'off' })
    }
  })
})
