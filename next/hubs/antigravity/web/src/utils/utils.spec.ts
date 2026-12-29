import { describe, expect, it, vi } from 'vitest'
import { kit } from '@/kit'
import { callbackPayload, checkOAuthCallback } from './callback'
import { ACCOUNT_STATUSES, asnMeta, formatCountdown, planTag, remainingPercent, statusMeta } from './format'

describe('OAuth callback', () => {
  it.each([
    ['', 'empty'],
    ['http://localhost:8085/callback?state=s&code=4/0Abc', 'ok'],
    ['code=4/0Abc&scope=email', 'ok'],
    ['4/0AbC-d_e', 'ok'],
    ['4%2F0AbC', 'ok'],
    ['http://localhost:8085/callback?error=access_denied', 'denied'],
    ['http://localhost:8085/callback', 'no_code'],
    ['http://localhost:8085/callback?state=s', 'no_code'],
    ['two words', 'no_code']
  ])('judges "%s" as %s', (raw, state) => {
    expect(checkOAuthCallback(raw)).toBe(state)
  })

  it('decodes a bare code and leaves a URL alone', () => {
    expect(callbackPayload(' 4%2F0Abc ')).toBe('4/0Abc')
    expect(callbackPayload('http://localhost/cb?code=4%2F0Abc')).toBe('http://localhost/cb?code=4%2F0Abc')
  })
})

describe('labels', () => {
  it.each([
    ['isp', 'low', '原生住宅 ISP · 低风险', 'success'],
    ['commercial', 'medium', '普通商业网 · 中风险', 'info'],
    ['business', 'medium', '普通商业网 · 中风险', 'info'],
    ['idc', 'high', '数据中心机房 · 高风险', 'danger'],
    ['rotating', 'medium', '动态轮换出口 · 中风险', 'warning'],
    ['dynamic', 'high', '动态轮换出口 · 高风险', 'danger'],
    ['unknown', '', '类型未知', 'info']
  ])('names network %s with %s risk', (asn_kind, asn_risk, label, type) => {
    expect(asnMeta({ asn_kind, asn_risk, asn_label: '' })).toEqual({ label, type })
  })

  it('uses the Hub label in the active language for a network class it does not know', () => {
    const egress = { asn_kind: 'mobile', asn_risk: 'low', asn_label: 'Mobile carrier / 移动运营商' }
    expect(asnMeta(egress).label).toBe('移动运营商 · 低风险')
    kit.preferences.setLocale('en')
    expect(asnMeta(egress).label).toBe('Mobile carrier · low risk')
  })

  it.each([
    ['g1-ultra-tier', '', 'Google AI Ultra', 'danger'],
    ['g1-pro-tier', '', 'Google AI Pro', 'primary'],
    ['free-tier', '', 'Free', 'info'],
    ['g1-pro-plus-tier', 'Google AI Pro Plus', 'Google AI Pro Plus', 'primary'],
    ['team_x', '', 'Team X', 'info'],
    ['', '', '', 'info']
  ])('names plan "%s"', (plan_type, plan_label, label, type) => {
    expect(planTag({ plan_type, plan_label })).toEqual({ planLabel: label, planTag: type })
  })

  it('includes verification_required and banned filter statuses and shows unknown status as it is', () => {
    kit.preferences.setLocale('zh')
    expect(ACCOUNT_STATUSES).toEqual(['active', 'verification_required', 'banned', 'rate_limited', 'auth_expired', 'error'])
    expect(statusMeta('verification_required')).toEqual({ label: '待二次验证', type: 'warning' })
    expect(statusMeta('banned')).toEqual({ label: '已封禁', type: 'danger' })
    expect(statusMeta('paused')).toEqual({ label: 'paused', type: 'info' })
    expect(statusMeta('')).toEqual({ label: '未知', type: 'info' })
    kit.preferences.setLocale('en')
    expect(statusMeta('verification_required')).toEqual({ label: 'Verification required', type: 'warning' })
    expect(statusMeta('banned')).toEqual({ label: 'Banned', type: 'danger' })
    kit.preferences.setLocale('zh')
  })
})

describe('quota', () => {
  it('turns used into left', () => {
    expect([12.5, 0, 130, null].map(remainingPercent)).toEqual([87.5, 100, 0, null])
  })

  it('counts down to a reset', () => {
    vi.useFakeTimers({ now: Date.parse('2026-12-29T00:00:00Z') })
    const texts = ['2026-12-31T04:00:00Z', '2026-12-29T02:30:00Z', '2026-12-29T00:00:30Z', '2026-12-28T00:00:00Z', null].map(formatCountdown)
    vi.useRealTimers()
    expect(texts).toEqual(['2d 4h', '2h 30m', '1m', '即将重置', '—'])
  })
})
