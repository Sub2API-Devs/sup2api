import { describe, expect, it } from 'vitest'
import type { ProtocolEvent } from '@/api/types'
import { CODEC, acmeChat, candidate, chat, chatReplaced, protocol } from './fixtures'
import { activatable, currentProvider, drawerTab, inboundOptions, matches, needsAttention, reverts, switchKind } from './protocols'

describe('protocols', () => {
  it('needs attention for an inactive candidate, a replacement, stale accounts, a warning or no inbound converter', () => {
    expect(needsAttention(protocol('openai.responses'))).toBe(false)
    expect(needsAttention(chat())).toBe(true)
    expect(needsAttention(chatReplaced())).toBe(true)
    expect(needsAttention(protocol('a.b', { accounts: { extra: 1, model_rule: 0, stale: 1 } }))).toBe(true)
    expect(needsAttention(protocol('a.b', { warnings: [{ code: 'converter_unhealthy', message: '' }] }))).toBe(true)
    const gone = protocol('a.b', { inbound: { active: null, candidates: [], choice: { provider: 'acme', chosen_by: null, chosen_at: null } } })
    expect(needsAttention(gone)).toBe(true)
    expect(needsAttention(protocol('a.b', { outbound: { active: null, candidates: [candidate(CODEC, { reason: 'outbound_not_replaceable', can_activate: false })], replaceable: false } }))).toBe(true)
  })

  it('tells a protocol nobody parses that a candidate can take', () => {
    const none = { active: null, choice: { provider: 'acme', chosen_by: null, chosen_at: null } }
    expect(activatable(protocol('a.b', { inbound: { ...none, candidates: [candidate(CODEC, { reason: 'owner_gone' })] } }))).toBe(true)
    expect(activatable(protocol('a.b', { inbound: { ...none, candidates: [candidate(CODEC, { reason: 'plugin_disabled', can_activate: false })] } }))).toBe(false)
    expect(activatable(chat())).toBe(false)
  })

  it('matches the search against the id and the name, and the platform', () => {
    const p = protocol('openai.chat')
    expect(matches(p, 'Chat Completions', ' completions ', null)).toBe(true)
    expect(matches(p, 'Chat Completions', 'OPENAI.', null)).toBe(true)
    expect(matches(p, 'Chat Completions', 'messages', null)).toBe(false)
    expect(matches(p, 'Chat Completions', '', 'anthropic')).toBe(false)
    expect(matches(p, 'Chat Completions', '', 'openai')).toBe(true)
  })

  it('lists the inbound providers once each: the one in force, the candidates, then an owner giving none', () => {
    expect(inboundOptions(chat()).map((o) => [o.provider, o.state, o.selectable])).toEqual([
      ['core', 'owner', true],
      [CODEC, 'inactive', true]
    ])
    expect(inboundOptions(chatReplaced()).map((o) => [o.provider, o.state, o.reason])).toEqual([
      [CODEC, 'replaced', ''],
      ['core', 'inactive', 'not_chosen']
    ])
    // The owner is gone: a candidate that cannot be activated is listed but not selectable, and neither is the owner.
    const gone = protocol('acme.chat', {
      owner: 'acme',
      inbound: { active: null, candidates: [candidate(CODEC, { reason: 'owner_gone' }), candidate('other', { reason: 'plugin_disabled', can_activate: false })], choice: { provider: 'acme', chosen_by: null, chosen_at: null } }
    })
    expect(inboundOptions(gone).map((o) => [o.provider, o.state, o.selectable])).toEqual([
      [CODEC, 'inactive', true],
      ['other', 'inactive', false],
      ['acme', 'none', false]
    ])
    // A choice whose provider gives nothing now: the owner, without a converter, cannot be switched to either.
    const waiting = protocol('acme.chat', { owner: 'acme', inbound: { active: null, candidates: [], choice: { provider: CODEC, chosen_by: 'a@b.c', chosen_at: '2026-12-01T00:00:00Z' } } })
    expect(inboundOptions(waiting)).toEqual([{ provider: 'acme', version: '', state: 'none', reason: '', selectable: false }])
    expect(currentProvider(waiting)).toBe(CODEC)
    // Nobody declares the protocol: no owner to list.
    expect(inboundOptions(protocol('x.y', { owner: '', inbound: { active: null, candidates: [], choice: { provider: '', chosen_by: null, chosen_at: null } } }))).toEqual([])
  })

  it('tells the three switches apart', () => {
    expect(switchKind(chat(), CODEC)).toBe('builtin')
    expect(switchKind(chatReplaced(), 'core')).toBe('restore')
    expect(switchKind(acmeChat(), CODEC)).toBe('switch')
    expect(switchKind(acmeChat(), 'acme')).toBe('restore')
  })

  it('keeps the latest automatic revert of each protocol, newest first', () => {
    const e = (id: number, protocol: string, action: ProtocolEvent['action']): ProtocolEvent => ({ id, at: '', action, protocol, side: 'inbound', from: CODEC, to: 'core', actor: null })
    expect(reverts([e(1, 'a', 'revert'), e(5, 'b', 'switch'), e(3, 'a', 'revert'), e(4, 'b', 'revert'), e(2, 'c', 'choose')]).map((x) => x.id)).toEqual([4, 3])
  })

  it('reads the drawer tab off the address', () => {
    expect(drawerTab('events')).toBe('events')
    expect(drawerTab(undefined)).toBe('converters')
    expect(drawerTab(['accounts'])).toBe('converters')
    expect(drawerTab('nope')).toBe('converters')
  })
})
