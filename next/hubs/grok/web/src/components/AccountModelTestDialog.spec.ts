import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { HubApiError } from '@subhub/web-kit'
import { testAccount } from '@/api/hub'
import type { GrokAccount, TestAccountResult } from '@/api/types'
import { localizeBilingualMessage, kit } from '@/kit'
import { makeAccount } from '@/testing/accounts'
import { dialogGlobal } from '@/testing/dialogs'
import AccountModelTestDialog from './AccountModelTestDialog.vue'

vi.mock('@/api/hub', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/api/hub')>()),
  testAccount: vi.fn()
}))
enableAutoUnmount(afterEach)

const send = vi.mocked(testAccount)
const passed: TestAccountResult = {
  ok: true,
  status_code: 200,
  latency_ms: 321,
  model: 'grok-4.6',
  response_model: 'grok-4.6-0101',
  protocol: 'chat',
  output_text: 'OK then',
  input_tokens: 5,
  output_tokens: 2,
  error_code: '',
  message: ''
}
const accounts = [1, 2, 3, 4, 5].map((id) => makeAccount({ id, status: id === 5 ? 'error' : 'active' }))

async function openDialog(account: GrokAccount | null) {
  const wrapper = mount(AccountModelTestDialog, {
    props: { visible: true, account, accounts },
    global: dialogGlobal
  })
  await flushPromises()
  const click = async (id: string) => {
    await wrapper.get(`[data-testid="${id}"]`).trigger('click')
    await flushPromises()
  }
  return { wrapper, click }
}

describe('AccountModelTestDialog', () => {
  beforeEach(() => {
    send.mockReset().mockResolvedValue(passed)
  })

  it('tests one account with the chosen protocol and prompt and shows the answer', async () => {
    const { wrapper, click } = await openDialog(accounts[0])
    await wrapper.get('[data-testid="test-protocol"]').findAll('input')[1].setValue(true)
    await wrapper.get('[data-testid="test-prompt"]').setValue('ping')
    await click('btn-start-test')
    expect(send.mock.calls).toEqual([[1, { model: 'grok-4.6', protocol: 'chat', prompt: 'ping' }, true]])
    for (const text of ['200', '321 ms', 'OK then', 'grok-4.6-0101', 'Chat Completions', '入 5 / 出 2']) {
      expect(wrapper.text()).toContain(text)
    }
    expect(wrapper.emitted('completed')).toHaveLength(1)
  })

  it('tests the normal accounts of the page, three at a time', async () => {
    const answers: (() => void)[] = []
    send.mockImplementation(() => new Promise((resolve) => answers.push(() => resolve(passed))))
    const { wrapper, click } = await openDialog(null)
    await click('btn-start-test')
    expect(send.mock.calls.map(([id]) => id)).toEqual([1, 2, 3])
    answers[0]()
    await flushPromises()
    expect(send.mock.calls.map(([id]) => id)).toEqual([1, 2, 3, 4])
    answers.slice(1).forEach((answer) => answer())
    await flushPromises()
    expect(wrapper.get('[data-testid="test-summary"]').text()).toContain('可用 4')
  })

  it('never sends two models of one account together, and stop skips the rest', async () => {
    let answer!: () => void
    send.mockImplementation(() => new Promise((resolve) => (answer = () => resolve(passed))))
    const { wrapper, click } = await openDialog(accounts[0])
    await click('btn-all-models')
    await click('btn-start-test')
    expect(send).toHaveBeenCalledTimes(1)
    await click('btn-stop-test')
    answer()
    await flushPromises()
    expect(send).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-testid="test-summary"]').text()).toBe('共 6 项 · 进行中 0 · 可用 1 · 不可用 0 · 已停止 5')
  })

  it('shows status and code of failures in the current language', async () => {
    send.mockRejectedValue(new HubApiError('proxy_error', () => localizeBilingualMessage('proxy down / 代理不可用'), 502))
    const { wrapper, click } = await openDialog(accounts[0])
    await click('btn-start-test')
    expect(wrapper.text()).toContain('502')
    expect(wrapper.text()).toContain('[proxy_error]')
    expect(wrapper.text()).toContain('代理不可用')
    kit.preferences.setLocale('en')
    await flushPromises()
    expect(wrapper.text()).toContain('proxy down')
  })

  it('drops the answers of a closed dialog', async () => {
    let answer!: () => void
    send.mockImplementation(() => new Promise((resolve) => (answer = () => resolve(passed))))
    const { wrapper, click } = await openDialog(null)
    await click('btn-start-test')
    await wrapper.setProps({ visible: false })
    answer()
    await flushPromises()
    expect(send).toHaveBeenCalledTimes(3)
    expect(wrapper.emitted('completed')).toBeUndefined()
  })
})
