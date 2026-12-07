import { describe, expect, it, vi } from 'vitest'
import type { AccountType } from '@/api/types'
import { applyCreateDefaults, createDefaults, protocolSuggestion, type CreateContext, type CreateDraft } from './createDefaults'
import { codex, codexImages, codexRules, openai } from './protocols/fixtures'

const core = { priority: 10, weight: 1, max_concurrency: 5, schedulable: true, rpm_limit: 0, tpm_limit: 0, model_limits: [] }
const ctx = (over: Partial<CreateContext> = {}): CreateContext => ({ core, ...over })

/** A Codex type with every manifest default the fill reads. */
const full = {
  ...codexRules,
  default_models: ['gpt-5.5', 'gpt-image-2'],
  default_model_mapping: { 'gpt-5': 'gpt-5.5' },
  default_limits: { max_concurrency: 3, rpm_limit: 60 },
  common_controls: { weight: { configurable: false, default: 2 }, tpm_limit: { default: 1000 } }
} as unknown as AccountType

describe('createDefaults: a new account\'s defaults in one step', () => {
  it('fills every field from the manifest: models, mapping, limits, controls and the protocols', () => {
    expect(createDefaults(full, ctx())).toEqual({
      ...core,
      max_concurrency: 3, rpm_limit: 60, weight: 2, tpm_limit: 1000,
      models: ['gpt-5.5', 'gpt-image-2'],
      model_mapping: { 'gpt-5': 'gpt-5.5' },
      protocols: null,
      extra_protocols: ['openai.chat'],
      model_protocols: { 'gpt-image-2': ['openai.images'] }
    })
    // A declared default of model_mapping wins over default_model_mapping.
    const declared = { ...full, common_controls: { model_mapping: { default: { a: 'b' } } } } as unknown as AccountType
    expect(createDefaults(declared, ctx()).model_mapping).toEqual({ a: 'b' })
    // No type: the core's values and nothing else.
    expect(createDefaults(null, ctx())).toEqual({ ...core, models: [], model_mapping: {}, protocols: null, extra_protocols: [], model_protocols: {} })
  })

  it('keeps of the suggestion only what the type serves now, and drops a rule left without a protocol', () => {
    const at = { ...codex, suggested_protocols: ['openai.chat', 'gemini.generate'], suggested_model_protocols: [
      { models: ['gpt-image-2'], protocols: ['openai.images', 'openai.responses', 'anthropic.count_tokens'] },
      { models: ['dall-e'], protocols: ['openai.images'] },
      { models: ['claude'], protocols: ['anthropic.messages'] }
    ] } as AccountType
    expect(protocolSuggestion(at)).toEqual({ extra: ['openai.chat'], rules: { 'gpt-image-2': ['openai.responses'], claude: ['anthropic.messages'] } })
    // A type suggesting nothing gives nothing.
    expect(protocolSuggestion(openai)).toEqual({ extra: [], rules: {} })
  })

  it('merges the plugin\'s createDefaults over the manifest, except fixed controls and unserved protocols', () => {
    const plugin = vi.fn(() => ({
      models: ['only'], model_mapping: { x: 'y' }, rpm_limit: 5, weight: 9, schedulable: false,
      extra_protocols: ['anthropic.messages', 'acme.chat'],
      model_protocols: [{ models: ['img'], protocols: ['openai.images', 'acme.chat'] }, { models: ['gone'], protocols: ['acme.chat'] }]
    }))
    const d = createDefaults(full, ctx({ plugin }))
    expect(plugin).toHaveBeenCalledWith(full)
    expect(d).toMatchObject({ models: ['only'], model_mapping: { x: 'y' }, rpm_limit: 5, schedulable: false, max_concurrency: 3, tpm_limit: 1000 })
    // weight is fixed by the type; the plugin cannot change it.
    expect(d.weight).toBe(2)
    expect([d.extra_protocols, d.model_protocols]).toEqual([[], { img: ['openai.images'] }])
    // full (codexImages) converts no Anthropic protocol, codex does; neither serves Images rules there.
    expect(createDefaults(codex, ctx({ plugin })).extra_protocols).toEqual(['anthropic.messages'])
    // A hook returning nothing keeps the manifest's.
    expect(createDefaults(full, ctx({ plugin: () => undefined }))).toEqual(createDefaults(full, ctx()))
  })

  it('fits an own-level caller\'s values into its caps after the plugin\'s', () => {
    const d = createDefaults(full, ctx({ own: true, plugin: () => ({ max_concurrency: 5000, priority: 900 }) }))
    expect([d.max_concurrency, d.priority]).toEqual([1000, 100])
  })
})

describe('applyCreateDefaults', () => {
  it('writes every default into a blank draft and counts the suggested entries', () => {
    const draft: Partial<CreateDraft> = { ...core, models: [], model_mapping: {}, protocols: null, extra_protocols: [], model_protocols: {} }
    const fill = applyCreateDefaults(draft, full, ctx())
    expect(draft).toEqual(createDefaults(full, ctx()))
    expect(fill.prefilled).toBe(2)
    expect(fill.written).toEqual(expect.arrayContaining(['models', 'model_mapping', 'extra_protocols', 'model_protocols', 'weight']))
  })

  it('makes untouched fields follow a new type and keeps changed ones', () => {
    const plain = { ...codexImages, suggested_protocols: [], default_models: ['m'] } as unknown as AccountType
    const draft: Partial<CreateDraft> = { ...core }
    applyCreateDefaults(draft, full, ctx())
    // The user changes the models and the extra protocols; the rules and the rest are untouched.
    draft.models = ['mine']
    draft.extra_protocols = []
    const fill = applyCreateDefaults(draft, plain, ctx(), { from: full })
    expect(draft.models).toEqual(['mine'])
    expect(draft.extra_protocols).toEqual([])
    expect(draft.model_protocols).toEqual({})
    expect([draft.model_mapping, draft.max_concurrency, draft.rpm_limit, draft.weight]).toEqual([{}, 5, 0, 1])
    expect(fill.written).not.toContain('models')
    expect(fill.prefilled).toBe(0)
    // Back: what is still plain's default follows again and is counted; the changed models stay.
    expect(applyCreateDefaults(draft, full, ctx(), { from: plain }).prefilled).toBe(2)
    expect([draft.models, draft.extra_protocols, draft.model_protocols]).toEqual([['mine'], ['openai.chat'], { 'gpt-image-2': ['openai.images'] }])
  })

  it('makes a fixed control follow even when changed, and starts the protocols over for other columns', () => {
    const draft: Partial<CreateDraft> = { ...core }
    applyCreateDefaults(draft, openai, ctx())
    draft.weight = 7
    draft.protocols = ['openai.chat']
    draft.extra_protocols = ['anthropic.messages']
    applyCreateDefaults(draft, full, ctx(), { from: openai })
    expect(draft.weight).toBe(2)
    expect([draft.protocols, draft.extra_protocols, draft.model_protocols]).toEqual([null, ['openai.chat'], { 'gpt-image-2': ['openai.images'] }])
  })

  it('follows a field the draft does not hold only when the type fixes it', () => {
    const at = { ...full, common_controls: { usage_limit: { default: { enabled: true } }, model_limits: { configurable: false, default: [] } } } as unknown as AccountType
    const fill = applyCreateDefaults({}, at, ctx(), { from: full })
    expect(fill.written).toContain('model_limits')
    expect(fill.written).not.toContain('usage_limit')
  })
})
