import { describe, expect, it } from 'vitest'
import { DEFAULT_AUTOMATION, SETTINGS_DEFAULTS, SETTINGS_RULES, THRESHOLD_DIRS } from './settings'

describe('settings schema & automation defaults', () => {
  it('defines safe off-by-default automation defaults', () => {
    expect(DEFAULT_AUTOMATION).toEqual({
      auto_reset_enabled: false,
      auto_reset_threshold_dir: 'gte',
      auto_reset_days: 3,
      auto_credits_enabled: false
    })
    expect(SETTINGS_DEFAULTS).toMatchObject(DEFAULT_AUTOMATION)
    expect(THRESHOLD_DIRS).toEqual(['gte', 'lte'])
  })

  it('declares validation rules for all 4 automation settings', () => {
    expect(SETTINGS_RULES.auto_reset_enabled).toEqual({ type: 'boolean' })
    expect(SETTINGS_RULES.auto_reset_threshold_dir).toEqual({ type: 'string', enum: THRESHOLD_DIRS })
    expect(SETTINGS_RULES.auto_reset_days).toEqual({ type: 'number', min: 0, max: 7 })
    expect(SETTINGS_RULES.auto_credits_enabled).toEqual({ type: 'boolean' })
  })
})
