import { describe, expect, it } from 'vitest'
import {
  formatAuthType,
  formatCents,
  formatPlanLabel,
  formatQuotaWindow,
  formatStatusMeta,
  planTagType
} from './format'

describe('utils/format', () => {
  it('labels plans, sign-in types and states', () => {
    expect(['SuperGrok', 'supergrok heavy', '', 'free_tier'].map(formatPlanLabel)).toEqual(['SuperGrok', 'SuperGrok Heavy', '未知', 'Free Tier'])
    expect(['SuperGrok', 'SuperGrok Heavy', ''].map(planTagType)).toEqual(['primary', 'danger', 'info'])
    expect(['grok_oauth', 'grok_device', 'grok_sso', 'import'].map((v) => formatAuthType(v).label)).toEqual(['OAuth', '设备码', 'Web SSO', '导入'])
    expect(['active', 'rate_limited', 'auth_expired', 'error'].map((v) => formatStatusMeta(v).label)).toEqual(['正常', '限流中', '授权过期', '异常'])
    expect(['weekly', 'monthly', 'daily', 'period', ''].map(formatQuotaWindow)).toEqual(['周额度', '月额度', '日额度', '本期额度', '本期额度'])
  })

  it('formats money', () => {
    expect([0, 1234, -50].map(formatCents)).toEqual(['$0.00', '$12.34', '-$0.50'])
  })
})
