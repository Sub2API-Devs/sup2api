import { enableAutoUnmount, flushPromises, mount, type DOMWrapper } from '@vue/test-utils'
import ElementPlus, { ElMessage, ElMessageBox, ElSelect } from 'element-plus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AccountsTable from '@/components/AccountsTable.vue'
import { kit, setAuthSession } from '@/kit'
import { HttpFailure, accountDto, egressDto, mockHub, type Call } from '@/testing/fixtures'
import AccountsView from './AccountsView.vue'

enableAutoUnmount(afterEach)

const overview = {
  total_accounts: 9,
  active: 4,
  active_sessions: 3,
  rate_limited: 1,
  auth_expired: 1,
  error: 2,
  verification_required: 5,
  banned: 6
}

const list = (...items: unknown[]) => ({
  'GET /api/v1/overview': overview,
  'GET /api/v1/accounts': { items, total: items.length, page: 1, page_size: 20 }
})

async function mountView() {
  const wrapper = mount(AccountsView, { global: { plugins: [ElementPlus] } })
  await flushPromises()
  return wrapper
}

type View = Awaited<ReturnType<typeof mountView>>
const byId = (wrapper: View, id: string) => wrapper.get(`[data-testid="${id}"]`)
// el-tag passes its attributes to the transition around it, which tests render as an element of its own.
const tagClasses = (tag: Pick<DOMWrapper<Element>, 'element' | 'get'>) => [...(tag.element.closest('.el-tag') ?? tag.get('.el-tag').element).classList]
const reads = (calls: Call[]) => calls.filter((call) => call.path === '/api/v1/accounts')
const emitRow = async (wrapper: View, event: 'rotate-key' | 'delete' | 'edit' | 'reauth') => {
  const table = wrapper.getComponent(AccountsTable)
  table.vm.$emit(event, table.props('accounts')[0])
  await flushPromises()
}

describe('AccountsView', () => {
  beforeEach(() => {
    setAuthSession('s2h_live', { id: 1, username: 'root', role: 'admin' })
    for (const kind of ['success', 'warning', 'error'] as const) vi.spyOn(ElMessage, kind).mockReturnValue(undefined as never)
  })

  afterEach(() => {
    kit.autoRefresh.useAutoRefreshState().refreshIntervalSec.value = 0
    vi.useRealTimers()
  })

  it('shows the six counters', async () => {
    mockHub(list())
    const wrapper = await mountView()
    const values = ['total', 'active', 'sessions', 'verification', 'banned', 'attention'].map((key) =>
      byId(wrapper, `stat-${key}`).get('.cxh-stat-value').text()
    )
    expect(values).toEqual(['9', '4', '3', '5', '6', '4'])
    expect(byId(wrapper, 'stat-attention').text()).toContain('限流 1 · 凭证失效 1 · 异常 2')
  })

  it('shows plan, project, quota left and exit of a healthy account', async () => {
    mockHub(list(accountDto()))
    const text = (await mountView()).getComponent(AccountsTable).text()
    for (const part of ['acc-1', 'user@example.com', 'Google AI Ultra', 'cloud-comp-123', '正常', '剩余 87.5%', '剩余 70%', 'gemini-4-carbon-high', '剩余 3%', '198.51.100.25', 'US · California · Los Angeles', '原生住宅 ISP · 低风险', '198.51.100.0/24']) {
      expect(text).toContain(part)
    }
    for (const part of ['待二次验证', '已封禁', '同 /24', '同家庭组']) expect(text).not.toContain(part)
  })

  it('offers the verification and appeal pages of restricted accounts', async () => {
    mockHub(
      list(
        accountDto({ id: 1, verify_url: 'https://accounts.google.com/signin/continue?plt=x' }),
        accountDto({ id: 2, status: 'error', ban_code: 'TOS_VIOLATION', appeal_url: 'https://support.google.com/appeal' }),
        accountDto({ id: 3, verify_url: 'javascript:alert(1)' })
      )
    )
    const wrapper = await mountView()
    const [verify, unsafe] = wrapper.findAll('[data-testid="verify-box"]')
    expect(verify.text()).toContain('待二次验证')
    expect(verify.get('a').attributes()).toMatchObject({
      href: 'https://accounts.google.com/signin/continue?plt=x',
      target: '_blank',
      rel: 'noopener noreferrer'
    })
    expect(unsafe.find('a').exists()).toBe(false)
    expect(unsafe.text()).toContain('已拦截')

    const ban = byId(wrapper, 'ban-box')
    expect(ban.text()).toContain('已封禁')
    expect(ban.text()).toContain('TOS_VIOLATION')
    expect(ban.get('a').attributes('href')).toBe('https://support.google.com/appeal')
  })

  it('warns about a data center exit, crowded subnets and used IPs without duplicating structured warnings', async () => {
    const egress = egressDto({
      asn_kind: 'idc',
      asn_risk: 'high',
      subnet_peers: [2, 3],
      tainted_by: '#5 (TOS_VIOLATION)',
      verdict: 'blocked',
      warnings: [
        'Data center exit / 机房出口',
        'Proxy host bad.proxy.io is on the high-risk proxy list / 代理域名 bad.proxy.io 命中高危代理商名单',
        'Shares /24 subnet 198.51.100.0/24 with 2 account(s) / 与 2 个账号共享同一 /24 子网 198.51.100.0/24',
        'Egress IP previously used by banned account #5 (TOS_VIOLATION) / 出口 IP 曾被已封禁账号 #5 (TOS_VIOLATION) 使用'
      ]
    })
    const rotatingEgress = egressDto({
      ip: '203.0.113.10',
      org: '',
      asn_kind: 'rotating',
      asn_risk: 'high',
      verdict: 'warn',
      warnings: [
        'Rotating proxy gateway pr.oxylabs.io lacks sticky session (cc + sessid) / 动态轮换网关 pr.oxylabs.io 未绑定国家与粘性会话'
      ]
    })
    mockHub(list(accountDto({ id: 1, egress }), accountDto({ id: 2, egress: rotatingEgress })))
    const wrapper = await mountView()
    expect(byId(wrapper, 'egress-asn').text()).toBe('数据中心机房 · 高风险')
    expect(tagClasses(byId(wrapper, 'egress-asn'))).toContain('el-tag--danger')
    expect(byId(wrapper, 'egress-peers').text()).toBe('同 /24 网段：#2, #3')
    expect(byId(wrapper, 'egress-tainted').text()).toContain('#5 (TOS_VIOLATION)')
    const fullText = wrapper.text()
    expect(fullText).toContain('体检未通过')
    expect(fullText).toContain('机房出口')
    expect(fullText).toContain('命中高危代理商名单')
    expect(fullText).toContain('出口 IP 会随请求变化')
    expect(fullText).not.toContain('Data center exit')
    expect(fullText).not.toContain('共享同一 /24 子网')
    expect(fullText).not.toContain('曾被已封禁账号')
    expect(fullText).not.toContain('未绑定国家与粘性会话')
  })

  it('marks linked family accounts, more strongly once one is banned', async () => {
    const group = { reset_at: '2027-01-05T00:00:00Z', reset_unix: 1, peer_ids: [2], peer_emails: ['peer@example.com'], banned_peer_ids: [], has_banned_peer: false, severity: 'warn', message: '' }
    mockHub(
      list(
        accountDto({ id: 1, family_group: group }),
        accountDto({ id: 3, family_group: { ...group, banned_peer_ids: [2], has_banned_peer: true, severity: 'blocked' } })
      )
    )
    const [warn, blocked] = (await mountView()).findAll('[data-testid="family-tag"]')
    expect(warn.text()).toBe('同家庭组 #2')
    expect(tagClasses(warn)).toContain('el-tag--warning')
    expect(blocked.text()).toBe('家庭组封禁风险 #2')
    expect(tagClasses(blocked)).toContain('el-tag--danger')
  })

  it('copes with an account the Hub knows little about', async () => {
    mockHub(list({ id: 4, status: 'active', quota: null, egress: null, family_group: null }))
    const text = (await mountView()).getComponent(AccountsTable).text()
    for (const part of ['未命名账号', '未分配项目', '暂无配额数据', '尚未体检', '直连']) expect(text).toContain(part)
  })

  it('sends search, status and plan, including verification_required and banned filters, starting over on page one', async () => {
    const calls = mockHub(list())
    const wrapper = await mountView()
    expect(reads(calls)[0].query).toEqual({ page: '1', page_size: '20' })
    const [status, plan] = wrapper.findAllComponents(ElSelect)
    const statusOptions = status.findAllComponents({ name: 'ElOption' }).map((opt) => ({
      value: opt.props('value'),
      label: opt.props('label')
    }))
    expect(statusOptions).toEqual([
      { value: '', label: '全部状态' },
      { value: 'active', label: '正常' },
      { value: 'verification_required', label: '待二次验证' },
      { value: 'banned', label: '已封禁' },
      { value: 'rate_limited', label: '限流中' },
      { value: 'auth_expired', label: '凭证失效' },
      { value: 'error', label: '异常' }
    ])
    await byId(wrapper, 'input-search').setValue(' ops ')
    status.vm.$emit('update:modelValue', 'verification_required')
    plan.vm.$emit('update:modelValue', 'g1-pro-tier')
    await byId(wrapper, 'btn-search').trigger('click')
    await flushPromises()
    expect(reads(calls).at(-1)?.query).toEqual({
      page: '1',
      page_size: '20',
      search: 'ops',
      status: 'verification_required',
      plan_type: 'g1-pro-tier'
    })
    status.vm.$emit('update:modelValue', 'banned')
    await byId(wrapper, 'btn-search').trigger('click')
    await flushPromises()
    expect(reads(calls).at(-1)?.query).toMatchObject({ status: 'banned' })
    expect(wrapper.text()).toContain('没有符合条件的账号')
  })

  it('does not filter by a search that is still being typed', async () => {
    const calls = mockHub(list())
    const wrapper = await mountView()
    await byId(wrapper, 'input-search').setValue('half a na')
    await byId(wrapper, 'btn-refresh').trigger('click')
    wrapper.findAllComponents(ElSelect)[0].vm.$emit('change', '')
    await flushPromises()
    expect(reads(calls)).toHaveLength(3)
    for (const call of reads(calls)) expect(call.query).not.toHaveProperty('search')
    expect(wrapper.text()).not.toContain('没有符合条件的账号')
    await byId(wrapper, 'input-search').trigger('keyup.enter')
    await flushPromises()
    expect(reads(calls).at(-1)?.query).toMatchObject({ search: 'half a na', page: '1' })
  })

  it('does not call a failed load an empty list', async () => {
    mockHub({})
    const text = (await mountView()).text()
    expect(text).toContain('账号列表加载失败')
    expect(text).not.toContain('暂无账号')
  })

  it('reloads on demand and, once switched on, every 30 seconds', async () => {
    vi.useFakeTimers()
    const calls = mockHub(list())
    const wrapper = await mountView()
    await byId(wrapper, 'btn-refresh').trigger('click')
    await flushPromises()
    expect(reads(calls)).toHaveLength(2)

    await byId(wrapper, 'switch-auto-refresh').get('input').trigger('change')
    expect(localStorage.getItem('antigravity_hub_auto_refresh')).toBe('30')
    await vi.advanceTimersByTimeAsync(30_000)
    expect(reads(calls)).toHaveLength(3)
  })

  it.each([
    ['btn-refresh-usage', '/api/v1/accounts/1/refresh-usage'],
    ['btn-check-egress', '/api/v1/accounts/1/check-egress']
  ])('runs %s for one account and reloads the list', async (button, path) => {
    const calls = mockHub({ ...list(accountDto()), [`POST ${path}`]: { account: accountDto(), egress: egressDto() } })
    const wrapper = await mountView()
    await byId(wrapper, button).trigger('click')
    await flushPromises()
    expect(calls.filter((call) => call.path === path)).toHaveLength(1)
    expect(ElMessage.success).toHaveBeenCalledTimes(1)
    expect(reads(calls)).toHaveLength(2)
  })

  it('keeps the console session and reloads when the upstream token was rejected', async () => {
    const calls = mockHub({
      ...list(accountDto()),
      'POST /api/v1/accounts/1/refresh-usage': () => {
        throw new HttpFailure(401, 'upstream_auth_rejected', 'refused / 令牌被拒绝')
      }
    })
    const wrapper = await mountView()
    await byId(wrapper, 'btn-refresh-usage').trigger('click')
    await flushPromises()
    expect(ElMessage.error).toHaveBeenCalledWith('令牌被拒绝')
    expect(ElMessage.success).not.toHaveBeenCalled()
    expect(kit.client.getAuthToken()).toBe('s2h_live')
    expect(reads(calls)).toHaveLength(2)
  })

  it('rotates a key after confirmation and shows the new one', async () => {
    vi.spyOn(ElMessageBox, 'confirm').mockResolvedValue('confirm' as never)
    mockHub({ ...list(accountDto()), 'POST /api/v1/accounts/1/rotate-key': { account_api_key: 'agh_ak_rotated', key_prefix: 'agh_ak_ro...' } })
    const wrapper = await mountView()
    await emitRow(wrapper, 'rotate-key')
    expect(wrapper.text()).toContain('agh_ak_rotated')
  })

  it('deletes only after confirmation', async () => {
    const calls = mockHub({ ...list(accountDto()), 'DELETE /api/v1/accounts/1': { deleted: true, id: 1 } })
    const deletes = () => calls.filter((call) => call.method === 'DELETE').length
    const confirm = vi.spyOn(ElMessageBox, 'confirm').mockRejectedValueOnce('cancel')
    const wrapper = await mountView()
    await emitRow(wrapper, 'delete')
    expect(deletes()).toBe(0)
    confirm.mockResolvedValueOnce('confirm' as never)
    await emitRow(wrapper, 'delete')
    expect(deletes()).toBe(1)
  })

  it('lets a viewer look but not act', async () => {
    setAuthSession('s2h_live', { id: 2, username: 'eve', role: 'viewer' })
    mockHub(list(accountDto()))
    const wrapper = await mountView()
    for (const id of ['btn-create', 'btn-test', 'btn-reauth', 'btn-refresh-usage', 'btn-check-egress']) {
      expect(byId(wrapper, id).attributes('disabled'), id).toBeDefined()
    }
  })
})
