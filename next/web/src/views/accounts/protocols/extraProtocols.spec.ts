import { describe, expect, it } from 'vitest'
import type { AccountType } from '@/api/types'
import { extraStates, staleExtrasOf } from './extraProtocols'
import { ep, selectable, type } from './fixtures'

/** A Codex type: Responses declared; chat and Anthropic Messages through a conversion. */
const codex: AccountType = type(['openai'], [ep('openai.responses', true), ep('anthropic.messages', false, 'fair', ['anthropic.messages', 'openai.responses'])], {
  selectable_protocols: [selectable('openai.chat', 'openai.responses', 'good'), selectable('anthropic.messages', 'openai.responses')]
})
const status = (a: Parameters<typeof extraStates>[0]) => extraStates(a, codex).map(s => [s.protocol, s.status])

describe('extra protocols of an account', () => {
  it('opens a ticked protocol for the models without a rule', () => {
    expect(status({ extra_protocols: ['openai.chat'] })).toEqual([['openai.chat', 'open']])
    const rules = [{ models: ['a', 'b'], protocols: ['openai.responses'] }, { models: ['c'], protocols: ['openai.chat'] }]
    expect(status({ extra_protocols: ['openai.chat'], model_protocols: rules })).toEqual([['openai.chat', 'open']])
    // With a model list only its models count; one without a rule keeps the tick in use.
    expect(status({ models: ['a', 'x'], extra_protocols: ['openai.chat'], model_protocols: rules })).toEqual([['openai.chat', 'open']])
  })

  it('is covered when the rules keep every model off it: a rule for the other models, or one for each listed model', () => {
    const rest = [{ models: ['*'], protocols: ['openai.responses'] }]
    expect(status({ extra_protocols: ['openai.chat'], model_protocols: rest })).toEqual([['openai.chat', 'covered']])
    expect(status({ models: ['a', 'b'], extra_protocols: ['openai.chat'], model_protocols: rest })).toEqual([['openai.chat', 'covered']])
    expect(status({ models: ['a'], extra_protocols: ['openai.chat'], model_protocols: [{ models: ['a'], protocols: ['openai.responses'] }] })).toEqual([['openai.chat', 'covered']])
    // A rule that names the protocol still serves it, though the tick itself opens nothing.
    expect(status({ extra_protocols: ['openai.chat'], model_protocols: [...rest, { models: ['a'], protocols: ['openai.chat'] }] })).toEqual([['openai.chat', 'open']])
    expect(status({ extra_protocols: ['openai.chat'], model_protocols: [{ models: ['*'], protocols: ['openai.chat'] }] })).toEqual([['openai.chat', 'open']])
  })

  it('is stale when the type has no conversion for it now, whatever the rules say', () => {
    expect(status({ extra_protocols: ['gemini.generate', 'openai.chat'], model_protocols: [{ models: ['*'], protocols: ['gemini.generate'] }] })).toEqual([['gemini.generate', 'stale'], ['openai.chat', 'covered']])
    expect(staleExtrasOf([{ extra_protocols: ['gemini.generate'] }, { extra_protocols: ['openai.chat', 'gemini.generate', 'foo.chat'] }, {}], codex)).toEqual(['gemini.generate', 'foo.chat'])
    // A type that is gone lists nothing to convert: everything is stale.
    expect(extraStates({ extra_protocols: ['openai.chat'] }, null).map(s => s.status)).toEqual(['stale'])
  })
})
