import { describe, expect, it } from 'vitest'
import { kit } from '@/kit'
import { checkOAuthCallback } from './callback'
import { ACCOUNT_STATUSES, asnMeta, planTag, statusMeta } from './format'

describe('OAuth callback', () => {
  it.each([
    ['', 'empty'],
    ['  "<>`  ', 'empty'],
    ['https://antigravity.google/oauth-callback?state=s&code=4/0Abc', 'ok'],
    [' "http://localhost:51234/?code=4/0Abc&state=xyz" ', 'ok'],
    ["'http://localhost:51234/?code=4/0Abc&amp;state=xyz'", 'ok'],
    ['<http://localhost:51234/?code=4%2F0Abc&amp;state=xyz>', 'ok'],
    ['`http://localhost:51234/oauth-callback#code=4/0Abc&state=xyz`', 'ok'],
    ['#code=4/0Abc&amp;state=xyz', 'ok'],
    ['code=4/0Abc&scope=email&state=s', 'ok'],
    ['?code=4%2F0Abc&state=s#', 'ok'],
    ['https://antigravity.google/oauth-callback?code=4/0Abc', 'incomplete'],
    ['http://localhost:51234/?code=4/0Abc%zz&state=s', 'incomplete'],
    ['http://localhost:51234/oauth-callback#code=4/0Abc%zz&state=s', 'incomplete'],
    ['code=4/0Abc;state=s', 'incomplete'],
    ['4/0AbC-d_e', 'incomplete'],
    ['4%2F0AbC', 'incomplete'],
    ['https://antigravity.google/oauth-callback?error=access_denied', 'denied'],
    ['http://localhost:51234/oauth-callback#error=access_denied', 'denied'],
    ['https://antigravity.google/oauth-callback', 'incomplete'],
    ['https://antigravity.google/oauth-callback?state=s', 'incomplete'],
    ['two words', 'incomplete']
  ])('judges "%s" as %s', (raw, state) => {
    expect(checkOAuthCallback(raw)).toBe(state)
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
