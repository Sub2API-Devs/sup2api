import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import type { PluginHost } from '@sub2api/host'
import {
  autoCreditsFormHint,
  automationAnswered,
  automationOf,
  autoResetFormHint,
  cachedAutomationDefaults,
  creditsBadgeView,
  creditsSnapshotText,
  formatDays,
  historyEntryMeta,
  invalidateAutomation,
  requestAutomation,
  resetBadgeTitle,
  resolveEffectivePolicy
} from './automation'
import { setHost, type AutomationSummary } from './host'

const t = (key: string, params?: Record<string, unknown>) => (params ? `${key}:${JSON.stringify(params)}` : key)

afterEach(() => {
  invalidateAutomation()
  setHost(null)
})

describe('resolveEffectivePolicy', () => {
  it('inherits global defaults when account fields are absent or set to inherit', () => {
    const defaults = {
      auto_reset_enabled: true,
      auto_reset_threshold_dir: 'lte' as const,
      auto_reset_days: 2.5,
      auto_credits_enabled: true
    }
    expect(resolveEffectivePolicy({}, defaults)).toEqual({
      auto_reset_mode: 'inherit',
      override_threshold_dir: '',
      override_days: null,
      auto_credits_mode: 'inherit',
      effective_auto_reset: true,
      effective_threshold_dir: 'lte',
      effective_days: 2.5,
      effective_auto_credits: true
    })
    expect(resolveEffectivePolicy({ auto_reset_mode: 'inherit', auto_credits_mode: 'inherit' }, defaults).effective_auto_reset).toBe(true)
  })

  it('applies per-account on/off overrides and partial threshold overrides', () => {
    const defaults = {
      auto_reset_enabled: false,
      auto_reset_threshold_dir: 'gte' as const,
      auto_reset_days: 3,
      auto_credits_enabled: false
    }

    // Account turns auto-reset ON, leaves days empty (inherits 3), overrides dir to lte
    expect(
      resolveEffectivePolicy({ auto_reset_mode: 'on', auto_reset_threshold_dir: 'lte', auto_reset_days: '' }, defaults)
    ).toEqual({
      auto_reset_mode: 'on',
      override_threshold_dir: 'lte',
      override_days: null,
      auto_credits_mode: 'inherit',
      effective_auto_reset: true,
      effective_threshold_dir: 'lte',
      effective_days: 3,
      effective_auto_credits: false
    })

    // Account turns auto-reset ON with custom days 4.5 and auto-credits ON
    expect(
      resolveEffectivePolicy({ auto_reset_mode: 'on', auto_reset_days: 4.5, auto_credits_mode: 'on' }, defaults)
    ).toEqual({
      auto_reset_mode: 'on',
      override_threshold_dir: '',
      override_days: 4.5,
      auto_credits_mode: 'on',
      effective_auto_reset: true,
      effective_threshold_dir: 'gte',
      effective_days: 4.5,
      effective_auto_credits: true
    })

    // Account explicitly forces OFF even when global is ON
    expect(
      resolveEffectivePolicy(
        { auto_reset_mode: 'off', auto_credits_mode: 'off' },
        { auto_reset_enabled: true, auto_reset_threshold_dir: 'gte', auto_reset_days: 3, auto_credits_enabled: true }
      )
    ).toMatchObject({
      auto_reset_mode: 'off',
      auto_credits_mode: 'off',
      effective_auto_reset: false,
      effective_auto_credits: false
    })
  })
})

describe('automation formatting helpers', () => {
  it('formats days, form hints, credits snapshots and full-window chips', () => {
    expect(formatDays(3)).toBe('3')
    expect(formatDays(2.5)).toBe('2.5')

    const pInheritOff = resolveEffectivePolicy({})
    expect(autoResetFormHint(t, pInheritOff)).toBe('automation.resetHintInheritOff')
    expect(autoCreditsFormHint(t, pInheritOff)).toBe('automation.creditsHintInheritOff')

    const pOn = resolveEffectivePolicy({ auto_reset_mode: 'on', auto_reset_days: 2, auto_credits_mode: 'on' })
    expect(autoResetFormHint(t, pOn)).toContain('automation.resetHintOverrideOn')
    expect(autoCreditsFormHint(t, pOn, { has_credits: true, unlimited: false, balance: '185.5', updated_at: 10 })).toContain('185.5')

    expect(creditsSnapshotText(t, undefined)).toBe('automation.creditsUnknown')
    expect(creditsSnapshotText(t, { has_credits: false, unlimited: true, updated_at: 1 })).toBe('automation.creditsUnlimited')
    expect(creditsSnapshotText(t, { has_credits: true, unlimited: false, balance: '42.0', updated_at: 1 })).toBe('automation.creditsBalance:{"balance":"42.0"}')
    expect(creditsSnapshotText(t, { has_credits: true, unlimited: false, updated_at: 1 })).toBe('automation.creditsAvailable')
    expect(creditsSnapshotText(t, { has_credits: false, unlimited: false, updated_at: 1 })).toBe('automation.creditsNone')

    // Credits chip: nothing when window is not full
    expect(creditsBadgeView(t, false, pOn, { has_credits: true, unlimited: false, balance: '50', updated_at: 1 })).toBeNull()
    // Full + auto_credits enabled -> info chip (with balance, unlimited, or generic)
    expect(creditsBadgeView(t, true, pOn, { has_credits: true, unlimited: false, balance: '50', updated_at: 1 })).toEqual({
      tone: 'info',
      label: 'automation.badgeCreditsBalance:{"balance":"50"}'
    })
    expect(creditsBadgeView(t, true, pOn, { has_credits: false, unlimited: true, updated_at: 1 })).toEqual({
      tone: 'info',
      label: 'automation.badgeCreditsUnlimited'
    })
    expect(creditsBadgeView(t, true, pOn, undefined)).toEqual({
      tone: 'info',
      label: 'automation.badgeCreditsActive'
    })
    // Full + auto_credits disabled -> shield chip only when account has credits
    expect(creditsBadgeView(t, true, pInheritOff, { has_credits: true, unlimited: false, balance: '120', updated_at: 1 })).toEqual({
      tone: 'neutral',
      label: 'automation.badgeCreditsShielded'
    })
    expect(creditsBadgeView(t, true, pInheritOff, { has_credits: false, unlimited: false, updated_at: 1 })).toBeNull()
  })

  it('formats history entries and multi-line badge tooltip', () => {
    setHost({ i18n: { locale: { value: 'zh' } }, t } as unknown as PluginHost)
    expect(historyEntryMeta(t, { ts: 99, kind: 'reset_failed', detail: 'upstream_error: no answer / 没有响应: status 500' }).summary).toBe(
      'upstream_error: 没有响应: status 500'
    )
    expect(historyEntryMeta(t, { ts: 100, kind: 'reset_ok', windows_reset: 2, remaining_days: 4.5, detail: 'rc_1' })).toEqual({
      tone: 'success',
      label: 'automation.historyKindResetOk',
      summary: 'automation.historyWindows:{"n":2} · automation.historyRemainingDays:{"days":"4.5"} · rc_1'
    })
    expect(historyEntryMeta(t, { ts: 101, kind: 'reset_no_credit' }).tone).toBe('warning')
    expect(historyEntryMeta(t, { ts: 102, kind: 'reset_nothing' }).tone).toBe('gray')
    expect(historyEntryMeta(t, { ts: 103, kind: 'reset_failed', outcome: 'timeout' })).toMatchObject({ tone: 'danger', summary: 'timeout' })
    expect(historyEntryMeta(t, { ts: 104, kind: 'credits_shielded', credits_balance: '80' })).toEqual({
      tone: 'info',
      label: 'automation.historyKindCreditsShielded',
      summary: 'automation.historyCreditsBalance:{"balance":"80"}'
    })
    expect(historyEntryMeta(t, { ts: 105, kind: 'credits_active' }).tone).toBe('info')
    expect(historyEntryMeta(t, { ts: 106, kind: 'custom_event' })).toEqual({ tone: 'gray', label: 'custom_event', summary: '' })

    const tip = resetBadgeTitle(t, (ms) => `AT(${ms})`, 2, {
      policy: resolveEffectivePolicy({ auto_reset_mode: 'on', auto_reset_days: 3 }),
      credits: { has_credits: true, unlimited: false, balance: '100', updated_at: 1 },
      last_event: { ts: 1700000000, kind: 'reset_ok', windows_reset: 2 }
    })
    expect(tip.split('\n')).toHaveLength(4)
    expect(tip).toContain('reset.badgeTitle:{"n":2}')
    expect(tip).toContain('automation.tooltipResetOn')
    expect(tip).toContain('automation.tooltipCredits')
    expect(tip).toContain('AT(1700000000000)')
  })
})

describe('automation batch summary cache', () => {
  it('batches requests in the same tick, caches piggybacked defaults, and invalidates cleanly', async () => {
    const payload: AutomationSummary = {
      defaults: { auto_reset_enabled: true, auto_reset_threshold_dir: 'lte', auto_reset_days: 2, auto_credits_enabled: false },
      accounts: {
        '10': { policy: resolveEffectivePolicy({ auto_reset_mode: 'on' }) }
      }
    }
    const post = vi.fn(async () => payload)
    setHost({ pluginApi: { post } } as unknown as PluginHost)

    requestAutomation(10)
    requestAutomation(11)
    await flushPromises()

    expect(post).toHaveBeenCalledTimes(1)
    expect(post).toHaveBeenCalledWith('/automation/summary', { account_ids: [10, 11] })
    expect(automationAnswered(10)).toBe(true)
    expect(automationAnswered(11)).toBe(true)
    expect(automationOf(10)?.policy.effective_auto_reset).toBe(true)
    expect(automationOf(11)).toBeUndefined()
    expect(cachedAutomationDefaults()).toEqual(payload.defaults)

    invalidateAutomation(10)
    expect(automationAnswered(10)).toBe(false)
    expect(automationAnswered(11)).toBe(true)

    invalidateAutomation()
    expect(automationAnswered(11)).toBe(false)
    expect(cachedAutomationDefaults().auto_reset_enabled).toBe(false)
  })
})
