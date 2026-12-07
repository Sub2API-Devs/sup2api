import { describe, expect, it } from 'vitest'
import type { AccountType } from '@/api/types'
import { newAccount } from './newAccount'
import { platformDefaults } from './platformDefaults'
import { codex, codexRules } from './protocols/fixtures'

const core = { priority: 10, weight: 1, max_concurrency: 0, rpm_limit: 0, tpm_limit: 0 }

/** A Codex type with every manifest default a new account reads. */
const full = {
  ...codexRules,
  default_models: ['gpt-5.5', 'gpt-image-2'],
  default_model_mapping: { 'gpt-5': 'gpt-5.5' },
  default_limits: { max_concurrency: 3000, rpm_limit: 60 },
  common_controls: { weight: { configurable: false, default: 200 }, tpm_limit: { default: 1000 } }
} as unknown as AccountType

describe('a new account\'s initial values', () => {
  it('starts from the core\'s blank values and every default its type declares', () => {
    expect(newAccount(full, core)).toEqual({
      controls: { ...core, max_concurrency: 3000, rpm_limit: 60, weight: 200, tpm_limit: 1000 },
      models: ['gpt-5.5', 'gpt-image-2'],
      model_mapping: { 'gpt-5': 'gpt-5.5' },
      protocols: null,
      extra_protocols: ['openai.chat'],
      model_protocols: [{ models: ['gpt-image-2'], protocols: ['openai.images'] }]
    })
    // A declared default of model_mapping wins over default_model_mapping.
    const declared = { ...full, common_controls: { model_mapping: { default: { a: 'b' } } } } as unknown as AccountType
    expect(newAccount(declared, core).model_mapping).toEqual({ a: 'b' })
    // No type: the core's values only.
    expect(newAccount(null, core)).toEqual({ controls: core, models: [], model_mapping: {}, protocols: null, extra_protocols: [], model_protocols: [] })
  })

  it('leaves out the suggested protocols the type cannot serve now, and a rule left without one', () => {
    const at = { ...codex, suggested_protocols: ['openai.chat', 'openai.images'], suggested_model_protocols: [
      { models: ['gpt-image-2'], protocols: ['openai.images', 'openai.responses', 'anthropic.count_tokens'] },
      { models: ['dall-e'], protocols: ['openai.images'] },
      { models: ['claude'], protocols: ['anthropic.messages'] }
    ] } as AccountType
    const n = newAccount(at, core)
    expect(n.extra_protocols).toEqual(['openai.chat'])
    expect(n.model_protocols).toEqual([{ models: ['gpt-image-2'], protocols: ['openai.responses'] }, { models: ['claude'], protocols: ['anthropic.messages'] }])
  })

  it('fits an own-level caller\'s values into its caps, except the fixed ones', () => {
    expect(newAccount(full, core, true).controls).toMatchObject({ max_concurrency: 1000, weight: 200, priority: 10 })
  })

  it('takes the platform defaults where the type declares nothing, and the type\'s where it does', () => {
    expect(newAccount(null, platformDefaults()).controls).toEqual(platformDefaults())
    expect(platformDefaults()).toMatchObject({ priority: 10, weight: 1, max_concurrency: 0, schedulable: true, auto_disable: true, spm_window_seconds: 60, model_limits: [] })
    expect(platformDefaults('own').max_concurrency).toBe(10)
    const declared = { ...codex, default_limits: { priority: 3, rpm_limit: 60 }, common_controls: { weight: { default: 5 }, schedulable: { configurable: false, default: false } } } as unknown as AccountType
    expect(newAccount(declared, platformDefaults()).controls).toEqual({ ...platformDefaults(), priority: 3, rpm_limit: 60, weight: 5, schedulable: false })
  })
})
