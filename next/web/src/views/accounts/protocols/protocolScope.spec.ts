import { describe, expect, it } from 'vitest'
import { protocolColumns, REST } from './protocolBinding'
import { entryAfterExit, flowModels, limitedOnlyExit, modelsServed, sameModels, scopeOf, withCell, withScope, withServedModels, type ScopeState } from './protocolScope'

const listed = ['gpt', 'claude-x']
import { ep, type } from './fixtures'

const cols = protocolColumns(type(['openai'], [ep('openai.chat', true), ep('openai.responses', true), ep('anthropic.messages', false, 'fair', ['openai.chat'])]))
const [chat, responses] = cols.own
const [anthropic] = cols.cross
const none = new Set<string>()
const start: ScopeState = { protocols: null, extra: [], rules: {} }

describe('protocol scope', () => {
  it('reads the saved fields as scopes', () => {
    const s: ScopeState = { protocols: null, extra: [], rules: { 'claude-x': ['openai.chat', 'openai.responses', 'anthropic.messages'] } }
    expect([chat, responses, anthropic].map(c => scopeOf(cols, s, c, listed, none))).toEqual(['all', 'all', 'some'])
    expect(scopeOf(cols, start, anthropic, listed, none)).toBe('off')
  })

  it('opens a conversion for every model in extra_protocols', () => {
    const s = withScope(cols, start, anthropic, 'all')
    expect(s).toEqual({ protocols: null, extra: ['anthropic.messages'], rules: {} })
  })

  it('calls a protocol a rule leaves out "chosen models"', () => {
    const s: ScopeState = { protocols: null, extra: [], rules: { gpt: ['openai.responses'] } }
    expect(scopeOf(cols, s, chat, listed, none)).toBe('some')
    expect(modelsServed(cols, s, chat, listed)).toEqual(['claude-x'])
    expect(withScope(cols, s, chat, 'all').rules).toEqual({})
  })

  it('writes the other models only when an own protocol is for chosen models', () => {
    const s = withScope(cols, start, responses, 'some')
    expect(s.protocols).toBeNull()
    expect(s.rules).toEqual({ [REST]: ['openai.chat'] })
    const back = withScope(cols, s, responses, 'all')
    expect(back.rules).toEqual({})
  })

  it('drops a model rule that comes back to what the other models get', () => {
    const on = withCell(cols, withScope(cols, start, anthropic, 'some'), 'claude-x', anthropic, true)
    expect(on.rules['claude-x']).toContain('anthropic.messages')
    expect(withCell(cols, on, 'claude-x', anthropic, false).rules).toEqual({})
  })

  it('closing a protocol takes it out of every rule and of protocols', () => {
    const s = withScope(cols, { protocols: null, extra: [], rules: { m: ['openai.chat'] } }, chat, 'off')
    expect(s.protocols).toEqual(['openai.responses'])
    expect(s.rules).toEqual({})
  })

  it('serves a conversion to exactly the chosen models', () => {
    const some = withScope(cols, start, anthropic, 'some')
    const s = withServedModels(cols, some, anthropic, ['a', 'b'], [])
    expect(modelsServed(cols, s, anthropic, ['a', 'b', 'c'])).toEqual(['a', 'b'])
    expect(withServedModels(cols, s, anthropic, ['b'], ['a', 'b']).rules).toEqual({ b: ['openai.chat', 'openai.responses', 'anthropic.messages'] })
  })

  it('finds the only open exit when it is limited to chosen models', () => {
    expect(limitedOnlyExit(cols, start, listed)).toBeUndefined()
    const limited = withServedModels(cols, withScope(cols, start, responses, 'some'), responses, ['gpt'], listed)
    expect(limitedOnlyExit(cols, limited, listed)).toBeUndefined()
    expect(limitedOnlyExit(cols, withScope(cols, limited, chat, 'off'), listed)).toBe(responses)
  })

  it('says what a column serves in the flow: every model, the listed ones, or nothing', () => {
    const s: ScopeState = { protocols: null, extra: [], rules: { 'claude-x': ['openai.chat', 'openai.responses', 'anthropic.messages'] } }
    expect([chat, anthropic].map(c => flowModels(cols, s, c, listed))).toEqual(['*', ['claude-x']])
    expect(flowModels(cols, start, anthropic, listed)).toBeUndefined()
    // Opened for chosen models that no model uses yet, it serves none.
    expect(flowModels(cols, start, anthropic, listed, new Set(['anthropic.messages']))).toEqual([])
  })

  it('compares the models of two columns, in any order', () => {
    expect(sameModels(['a', 'b'], ['b', 'a'])).toBe(true)
    expect(sameModels('*', '*')).toBe(true)
    expect(sameModels(undefined, undefined)).toBe(true)
    expect(sameModels(['a'], ['a', 'b'])).toBe(false)
    expect(sameModels('*', ['a'])).toBe(false)
    expect(sameModels(undefined, [])).toBe(false)
  })

  it('moves an entry with its exit: following it, or keeping what of its own the exit still serves', () => {
    expect(entryAfterExit(['a'], true, ['b', 'c'])).toEqual(['b', 'c'])
    expect(entryAfterExit('*', true, [])).toEqual([])
    expect(entryAfterExit(['a', 'b'], false, ['b', 'c'])).toEqual(['b'])
    expect(entryAfterExit(['a'], false, '*')).toEqual(['a'])
    expect(entryAfterExit('*', false, ['c'])).toEqual(['c'])
    // Nothing of its own left: it is closed.
    expect(entryAfterExit(['a'], false, ['c'])).toBeUndefined()
  })
})
