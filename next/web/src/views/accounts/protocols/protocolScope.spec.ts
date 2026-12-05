import { describe, expect, it } from 'vitest'
import { protocolColumns, REST } from './protocolBinding'
import { modelsServed, scopeOf, withCell, withScope, withServedModels, type ScopeState } from './protocolScope'
import { ep, type } from './fixtures'

const cols = protocolColumns(type(['openai'], [ep('openai.chat', true), ep('openai.responses', true), ep('anthropic.messages', false, 'fair', ['openai.chat'])]))
const [chat, responses] = cols.own
const [anthropic] = cols.cross
const none = new Set<string>()
const start: ScopeState = { protocols: null, extra: [], rules: {} }

describe('protocol scope', () => {
  it('reads the saved fields as scopes', () => {
    const s: ScopeState = { protocols: null, extra: [], rules: { 'claude-x': ['openai.chat', 'openai.responses', 'anthropic.messages'] } }
    expect([chat, responses, anthropic].map(c => scopeOf(cols, s, c, none))).toEqual(['all', 'all', 'some'])
    expect(scopeOf(cols, start, anthropic, none)).toBe('off')
  })

  it('opens a conversion for every model in extra_protocols', () => {
    const s = withScope(cols, start, anthropic, 'all')
    expect(s).toEqual({ protocols: null, extra: ['anthropic.messages'], rules: {} })
  })

  it('writes the other models only when an own protocol is for chosen models', () => {
    const s = withScope(cols, start, responses, 'some')
    expect(s.protocols).toBeNull()
    expect(s.rules).toEqual({ [REST]: ['openai.chat'] })
    const back = withScope(cols, s, responses, 'all')
    expect(back.rules).toEqual({})
  })

  it('drops a model rule that comes back to what the other models get', () => {
    const on = withCell(cols, withScope(cols, start, anthropic, 'some'), 'claude-x', anthropic)
    expect(on.rules['claude-x']).toContain('anthropic.messages')
    expect(withCell(cols, on, 'claude-x', anthropic).rules).toEqual({})
  })

  it('closing a protocol takes it out of every rule and of protocols', () => {
    const s = withScope(cols, { protocols: null, extra: [], rules: { m: ['openai.chat'] } }, chat, 'off')
    expect(s.protocols).toEqual(['openai.responses'])
    expect(s.rules).toEqual({})
  })

  it('serves a conversion to exactly the chosen models', () => {
    const some = withScope(cols, start, anthropic, 'some')
    const s = withServedModels(cols, some, anthropic, ['a', 'b'])
    expect(modelsServed(s, anthropic).sort()).toEqual(['a', 'b'])
    expect(withServedModels(cols, s, anthropic, ['b']).rules).toEqual({ b: ['openai.chat', 'openai.responses', 'anthropic.messages'] })
  })
})
