import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@sub2api/host'
import { i18n } from '@/i18n'
import type { ConverterImpact } from '@/api/types'

const mocks = vi.hoisted(() => ({ put: vi.fn(), confirm: vi.fn(), toast: vi.fn() }))
vi.mock('@sub2api/host', async (original) => ({ ...(await original<object>()), api: { put: mocks.put } }))
vi.mock('@sub2api/ui', async (original) => ({ ...(await original<object>()), confirm: mocks.confirm, toast: mocks.toast }))

import { CODEC, acmeChat, candidate, chat, chatReplaced, protocol } from './fixtures'
import { switchKind } from './protocols'
import { switchInbound } from './converterSwitch'

const t = (key: string, named: Record<string, unknown> = {}) => i18n.global.t(key, named)
const names = { protocol: 'Chat Completions', provider: (id: string) => (id === 'core' ? 'Built-in' : id) }
const PATH = '/protocols/openai.chat/converters/inbound'
const IMPACT: ConverterImpact = { endpoints: ['chat_completions'], accounts: 15, account_types: [{ plugin_key: 'codex', type: 'codex_oauth', label: { en: 'Codex OAuth', zh: 'Codex OAuth' }, accounts: 15 }] }

describe('switchInbound', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    i18n.global.locale.value = 'en'
    mocks.confirm.mockResolvedValue(true)
    mocks.put.mockImplementation(async (_path: string, body: { dry_run?: boolean }) => (body.dry_run ? { impact: IMPACT } : chat()))
  })

  it('replaces a built-in converter: the impact of a dry run in a danger confirmation, then the confirmed switch', async () => {
    expect(await switchInbound(t, chat(), CODEC, names)).toBe('done')
    expect(mocks.put.mock.calls).toEqual([
      [PATH, { provider: CODEC, dry_run: true }],
      [PATH, { provider: CODEC, confirm_builtin: true }]
    ])
    const asked = mocks.confirm.mock.calls[0][0]
    expect(asked).toMatchObject({ danger: true, title: t('protocols.switch.builtinTitle'), confirmText: t('protocols.switch.builtinConfirm') })
    expect(asked.message).toContain('Chat Completions')
    expect(asked.message).toContain('chat_completions')
    expect(asked.message).toContain('Codex OAuth (15)')
    expect(asked.message).toContain('15 accounts')
    // The dry run came before the question.
    expect(mocks.put.mock.invocationCallOrder[0]).toBeLessThan(mocks.confirm.mock.invocationCallOrder[0])
    expect(mocks.toast).toHaveBeenCalledWith(t('protocols.switch.done'), 'success')
  })

  it('gives the side back to the owner with the provider alone', async () => {
    expect(await switchInbound(t, chatReplaced(), 'core', names)).toBe('done')
    expect(mocks.put.mock.calls).toEqual([[PATH, { provider: 'core' }]])
    expect(mocks.confirm).toHaveBeenCalledWith({ message: t('protocols.switch.restore', { owner: 'Built-in', protocol: 'Chat Completions' }) })
  })

  it("switches a plugin's protocol with the provider alone, naming both providers", async () => {
    expect(await switchInbound(t, acmeChat(), CODEC, { ...names, protocol: 'acme.chat' })).toBe('done')
    expect(mocks.put.mock.calls).toEqual([['/protocols/acme.chat/converters/inbound', { provider: CODEC }]])
    expect(mocks.confirm).toHaveBeenCalledWith({ message: t('protocols.switch.confirm', { protocol: 'acme.chat', from: 'acme', to: CODEC }) })
  })

  it('names no previous provider when nobody provides the side (its owner is gone)', async () => {
    const orphan = protocol('gone.chat', { owner: '', inbound: { active: null, candidates: [candidate(CODEC, { reason: 'owner_gone' })], choice: { provider: '', chosen_by: null, chosen_at: null } } })
    expect(switchKind(orphan, CODEC)).toBe('switch')
    await switchInbound(t, orphan, CODEC, { ...names, protocol: 'gone.chat' })
    expect(mocks.confirm).toHaveBeenCalledWith({ message: t('protocols.switch.confirmFirst', { protocol: 'gone.chat', to: CODEC }) })
  })

  it('asks nothing more of the server when the confirmation is refused', async () => {
    mocks.confirm.mockResolvedValue(false)
    expect(await switchInbound(t, chat(), CODEC, names)).toBe('none')
    expect(mocks.put).toHaveBeenCalledTimes(1) // the dry run
    expect(await switchInbound(t, acmeChat(), CODEC, names)).toBe('none')
    expect(mocks.put).toHaveBeenCalledTimes(1)
    expect(mocks.toast).not.toHaveBeenCalled()
  })

  it('answers stale on 409 builtin_replace_unconfirmed: the protocol is built in now', async () => {
    mocks.put.mockRejectedValue(new ApiError(409, { code: 'builtin_replace_unconfirmed', message: 'needs confirm_builtin' }))
    expect(await switchInbound(t, acmeChat(), CODEC, names)).toBe('stale')
    expect(mocks.toast).toHaveBeenCalledWith(t('protocols.switch.stale'), 'warning')
  })

  it('shows any other failure, of the dry run too, and changes nothing', async () => {
    mocks.put.mockRejectedValue(new ApiError(400, { code: 'invalid_argument', message: 'no converter of this provider' }))
    expect(await switchInbound(t, chat(), CODEC, names)).toBe('none')
    expect(mocks.confirm).not.toHaveBeenCalled()
    expect(mocks.toast).toHaveBeenCalledWith(expect.any(String), 'error')
  })
})
