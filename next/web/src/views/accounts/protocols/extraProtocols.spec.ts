import { describe, expect, it } from 'vitest'
import type { AccountType } from '@/api/types'
import { accountMarks, extraStates, staleExtras } from './extraProtocols'
import { ep, selectable, type } from './fixtures'

/** A Codex type: Responses declared; chat and Anthropic Messages through a conversion. */
const codex: AccountType = type(['openai'], [ep('openai.responses', true), ep('anthropic.messages', false, 'fair', ['anthropic.messages', 'openai.responses'])], {
  selectable_protocols: [selectable('openai.chat', 'openai.responses', 'good'), selectable('anthropic.messages', 'openai.responses')]
})
const status = (a: Parameters<typeof extraStates>[0]) => extraStates(a, codex).map(s => [s.protocol, s.status, s.byDefault, s.overridden])

describe('extra protocols of an account', () => {
  it('opens a ticked protocol for every model without a rule, and counts the models a rule keeps off it', () => {
    expect(status({ extra_protocols: ['openai.chat'] })).toEqual([['openai.chat', 'open', true, 0]])
    const rules = [{ models: ['a', 'b'], protocols: ['openai.responses'] }, { models: ['c'], protocols: ['openai.chat'] }]
    expect(status({ extra_protocols: ['openai.chat'], model_protocols: rules })).toEqual([['openai.chat', 'open', true, 2]])
    // With a model list only its models count; one without a rule keeps the tick in use.
    expect(status({ models: ['a', 'x'], extra_protocols: ['openai.chat'], model_protocols: rules })).toEqual([['openai.chat', 'open', true, 1]])
  })

  it('is covered when the rules keep every model off it: a rule for the other models, or one for each listed model', () => {
    const rest = [{ models: ['*'], protocols: ['openai.responses'] }]
    expect(status({ extra_protocols: ['openai.chat'], model_protocols: rest })).toEqual([['openai.chat', 'covered', false, 0]])
    expect(status({ models: ['a', 'b'], extra_protocols: ['openai.chat'], model_protocols: rest })).toEqual([['openai.chat', 'covered', false, 2]])
    expect(status({ models: ['a'], extra_protocols: ['openai.chat'], model_protocols: [{ models: ['a'], protocols: ['openai.responses'] }] })).toEqual([['openai.chat', 'covered', false, 1]])
    // A rule that names the protocol still serves it, though the tick itself opens nothing.
    expect(status({ extra_protocols: ['openai.chat'], model_protocols: [...rest, { models: ['a'], protocols: ['openai.chat'] }] })).toEqual([['openai.chat', 'open', false, 0]])
    expect(status({ extra_protocols: ['openai.chat'], model_protocols: [{ models: ['*'], protocols: ['openai.chat'] }] })).toEqual([['openai.chat', 'open', false, 0]])
  })

  it('is stale when the type has no conversion for it now, whatever the rules say', () => {
    expect(status({ extra_protocols: ['gemini.generate', 'openai.chat'], model_protocols: [{ models: ['*'], protocols: ['gemini.generate'] }] })).toEqual([['gemini.generate', 'stale', false, 0], ['openai.chat', 'covered', false, 0]])
    expect(staleExtras([{ extra_protocols: ['gemini.generate'] }, { extra_protocols: ['openai.chat', 'gemini.generate', 'foo.chat'] }, {}], codex)).toEqual(['gemini.generate', 'foo.chat'])
    // A type that is gone lists nothing to convert: everything is stale.
    expect(extraStates({ extra_protocols: ['openai.chat'] }, null).map(s => s.status)).toEqual(['stale'])
  })

  it('counts the open extra protocols into the converted mark of their platform', () => {
    const marks = (a: Parameters<typeof accountMarks>[0]) => accountMarks(a, codex).map(m => [m.platform, m.converted, m.columns.map(c => c.key), m.extras.map(s => s.protocol)])
    expect(marks({})).toEqual([['openai', false, ['openai.responses'], []]])
    expect(marks({ extra_protocols: ['openai.chat', 'anthropic.messages', 'gemini.generate'] })).toEqual([
      ['openai', false, ['openai.responses'], []],
      ['openai', true, [], ['openai.chat']],
      ['anthropic', true, [], ['anthropic.messages']]
    ])
    // A rule turning the same protocol on for a model stays told with its models; a covered one is not marked.
    expect(marks({ extra_protocols: ['anthropic.messages'], model_protocols: [{ models: ['a'], protocols: ['anthropic.messages'] }] })[1]).toEqual(['anthropic', true, ['anthropic.messages'], ['anthropic.messages']])
    expect(marks({ extra_protocols: ['openai.chat'], model_protocols: [{ models: ['*'], protocols: ['openai.responses'] }] })).toHaveLength(1)
  })
})

