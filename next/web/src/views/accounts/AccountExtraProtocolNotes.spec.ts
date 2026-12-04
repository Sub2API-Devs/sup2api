import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import type { Account } from '@/api/types'
import { i18n } from '@/i18n'
import { ep, selectable, type } from './protocols/fixtures'
import AccountExtraProtocolNotes from './AccountExtraProtocolNotes.vue'

// The platform list falls back to the built-in catalog.
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { get: vi.fn().mockRejectedValue(new Error('offline')) } }))

const responses = type(['openai'], [ep('openai.responses', true)], { selectable_protocols: [selectable('openai.chat', 'openai.responses', 'good'), selectable('anthropic.messages', 'openai.responses')] })
const render = (account: Partial<Account>) => mount(AccountExtraProtocolNotes, { props: { account: account as Account, accountType: responses }, global: { plugins: [i18n] } })
const note = (w: ReturnType<typeof render>, name: 'stale' | 'covered') => w.find(`[data-testid="extra-protocols-${name}"]`)

describe('notes on the extra protocols of an account', () => {
  beforeEach(() => {
    i18n.global.locale.value = 'zh'
  })

  it('says nothing while every ticked protocol serves some model', () => {
    const w = render({ extra_protocols: ['openai.chat'], model_protocols: [{ models: ['a'], protocols: ['openai.responses'] }] })
    expect([note(w, 'stale').exists(), note(w, 'covered').exists()]).toEqual([false, false])
  })

  it('lists the ticked protocols the model rules cover, which served_protocols leaves out', () => {
    const w = render({ extra_protocols: ['openai.chat', 'anthropic.messages'], model_protocols: [{ models: ['*'], protocols: ['openai.responses', 'anthropic.messages'] }], served_protocols: [] })
    expect(note(w, 'covered').text()).toBe('已勾选但被模型的协议限定盖住，目前不对任何模型开放：Chat Completions')
    expect(note(w, 'stale').exists()).toBe(false)
  })

  it('lists the stale ones as the server marks them, and by the type when the account comes without served_protocols', () => {
    const stale = { protocol: 'gemini.generate', via: 'converted' as const, grade: 'fair' as const, models: [], source: 'extra' as const, stale: true }
    const w = render({ extra_protocols: ['gemini.generate', 'openai.chat'], served_protocols: [stale] })
    expect(note(w, 'stale').text()).toBe('已勾选但当前没有可用的转换器：generateContent。转换器恢复后会自动恢复开放。')
    expect(note(w, 'covered').exists()).toBe(false)
    expect(note(render({ extra_protocols: ['foo.chat'] }), 'stale').text()).toContain('foo.chat')
  })
})
