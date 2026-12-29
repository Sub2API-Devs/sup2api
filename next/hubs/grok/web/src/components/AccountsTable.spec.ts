import { afterEach, describe, expect, it } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import type { GrokAccount } from '@/api/types'
import { makeAccount } from '@/testing/accounts'
import AccountOverviewCards from './AccountOverviewCards.vue'
import AccountsTable from './AccountsTable.vue'

enableAutoUnmount(afterEach)

async function mountTable(fields: Partial<GrokAccount>, readonly = false) {
  const wrapper = mount(AccountsTable, {
    props: { accounts: [makeAccount(fields)], busyMap: {}, readonly },
    global: { plugins: [ElementPlus] },
    attachTo: document.body
  })
  await flushPromises()
  return wrapper
}

describe('AccountsTable', () => {
  it('shows who the account is, its plan, quota, identity, key and latest error', async () => {
    const table = await mountTable({
      user_id: 'u-1',
      team_id: 't-1',
      plan_type: 'SuperGrok Heavy',
      quota_window_key: 'weekly',
      quota_used_percent: 81.6,
      quota_reset_at: new Date(Date.now() + 90_000_000).toISOString(),
      monthly_used_cents: 1250,
      monthly_limit_cents: 10_000,
      prepaid_balance_cents: 500,
      agent_id: 'agent-1',
      base_url: 'https://api.x.ai/v1',
      proxy_display: 'http://proxy:1',
      account_api_key_prefix: 'gkh_ak_abc',
      active_sessions: 2,
      status: 'rate_limited',
      last_error: 'slow down / 请求过快'
    })
    const text = table.text()
    for (const part of [
      'grok-07', 'user7@example.com', '用户：u-1', '团队：t-1', 'SuperGrok Heavy', '周额度', '已用 81.6%', '1d 0h',
      '$12.50 / $100.00', '$5.00', 'agent-1', 'api.x.ai/v1', 'http://proxy:1', 'gkh_ak_abc', '活跃会话 2', '限流中', '请求过快'
    ]) {
      expect(text, part).toContain(part)
    }
  })

  it('shows an unknown quota as unknown, not as unused', async () => {
    const table = await mountTable({})
    expect(table.get('.cxh-quota').text()).toBe('本期额度—')
  })

  it('emits the row actions and offers none to a viewer', async () => {
    const table = await mountTable({})
    for (const button of table.findAll('.cxh-row-ops > .el-button')) await button.trigger('click')
    expect(Object.keys(table.emitted())).toEqual(
      expect.arrayContaining(['copy-key', 'show-key', 'rotate-key', 'test', 'test-model', 'refresh-usage'])
    )
    const viewer = await mountTable({}, true)
    expect(viewer.findAll('.cxh-row-ops .el-button').every((b) => b.attributes('disabled') !== undefined)).toBe(true)
  })

  it('has no control to switch an account on or off', async () => {
    const table = await mountTable({})
    expect(table.find('.el-switch').exists()).toBe(false)
    expect(table.text()).not.toMatch(/启用|停用|禁用/)
  })
})

describe('AccountOverviewCards', () => {
  it('shows the six counters and none for disabled accounts', () => {
    const stats = { total_accounts: 16, active: 10, active_sessions: 25, rate_limited: 3, auth_expired: 2, error: 1 }
    const cards = mount(AccountOverviewCards, { props: { stats }, global: { plugins: [ElementPlus] } })
    expect(cards.findAll('.cxh-stat-card').map((c) => [c.get('.cxh-stat-label').text(), c.get('.cxh-stat-value').text()])).toEqual([
      ['总账号数', '16'],
      ['正常', '10'],
      ['活跃会话', '25'],
      ['限流中', '3'],
      ['授权过期', '2'],
      ['异常', '1']
    ])
  })
})
