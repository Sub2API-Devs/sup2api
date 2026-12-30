import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ref } from 'vue'
import { ApiError, type PluginHost } from '@sub2api/host'
import CodexResetTab from './CodexResetTab.vue'
import { clearAutomation, resolveEffectivePolicy } from './automation'
import { setHost } from './host'

// A plugin host whose t() returns the key; the plugin API answers POSTs from
// `answer`, confirm() says yes. The core API answers the snapshot read after
// a reset refreshed the usage (`quotaAfter`).
type Answer = (path: string, body: any) => unknown
let answer: Answer
let calls: Array<{ path: string; body: any }>
let host: any

const CREDITS = {
  available_count: 2,
  credits: [
    { id: 'soon', title: 'Referral reset', description: 'Thanks', status: 'available', granted_at: 1700000000, expires_at: 1800000000 },
    { id: 'never', title: '', description: '', status: 'available', granted_at: 1700000000, expires_at: null }
  ]
}
const QUOTA = { windows: [{ key: '5h', utilization: 100, resets_at: '2026-11-10T12:00:00Z' }] }
const REFRESHED = { windows: [{ key: '5h', utilization: 0, resets_at: '2026-11-10T17:00:00Z' }] }
let quotaAfter: unknown

function fakeHost(canReset = true, actions = ['account:update'], canView = false): PluginHost {
  const post = vi.fn(async (path: string, body?: unknown) => {
    calls.push({ path, body })
    const r = answer(path, body)
    if (r instanceof Error) throw r
    return r
  })
  return {
    t: (key: string, params?: Record<string, unknown>) => (params ? `${key}:${JSON.stringify(params)}` : key),
    i18n: { locale: ref('en'), formatDateTime: (v: unknown) => `T(${Number(v)})`, t: (k: string) => k, text: (v: unknown) => String(v ?? '') },
    can: (p: string) => (p === 'codex:reset' && canReset) || (p === 'codex:view' && canView),
    permissions: { hasAction: (a: string) => actions.includes(a) },
    confirm: vi.fn(async () => true),
    toast: vi.fn(),
    api: {
      get: vi.fn(async () => {
        if (quotaAfter instanceof Error) throw quotaAfter
        return quotaAfter
      })
    },
    pluginApi: { post }
  } as unknown as PluginHost
}

let wrapper: VueWrapper | null = null
async function mountTab(canReset = true, actions?: string[], canView = false) {
  host = fakeHost(canReset, actions, canView)
  setHost(host)
  wrapper = mount(CodexResetTab, { props: { account: { id: 29, name: 'plus', quota: QUOTA } }, attachTo: document.body })
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  calls = []
  quotaAfter = new Error('unexpected')
  answer = (path) => (path === '/reset-credits/list' ? structuredClone(CREDITS) : new Error('unexpected'))
})
afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  clearAutomation()
  setHost(null)
})

describe('CodexResetTab', () => {
  it('asks nothing and says why without account:update at any scope', async () => {
    const w = await mountTab(true, ['account:read'])
    expect(calls).toEqual([])
    expect(w.find('[data-testid="codex-reset-needs-update"]').exists()).toBe(true)
    expect(w.find('[data-testid="codex-reset-use-next"]').exists()).toBe(false)
  })

  it('lists the available resets and the used-up window', async () => {
    const w = await mountTab()
    expect(calls[0]).toEqual({ path: '/reset-credits/list', body: { account_id: 29 } })
    expect(w.get('[data-testid="codex-reset-count"]').text()).toBe('2')
    expect(w.findAll('[data-testid="codex-reset-credit"]')).toHaveLength(2)
    expect(w.text()).toContain('reset.fullHint')
  })

  it('lists the used resets too, after the usable ones, dimmed and without a button', async () => {
    answer = () => ({
      available_count: 1,
      credits: [
        { id: 'old', title: 'Full reset', description: '', status: 'redeemed', granted_at: 1600000000, expires_at: null },
        { id: 'new', title: '', description: '', status: 'available', granted_at: 1700000000, expires_at: null }
      ]
    })
    const w = await mountTab()
    const rows = w.findAll('[data-testid="codex-reset-credit"]')
    expect(rows.map((r) => r.attributes('data-status'))).toEqual(['available', 'redeemed'])
    expect(rows[0].text()).toContain('reset.status.available')
    expect(rows[1].text()).toContain('reset.status.redeemed')
    expect(rows[1].classes()).toContain('codex-reset-item--spent')
    expect(rows[0].findAll('button')).toHaveLength(1)
    expect(rows[1].findAll('button')).toHaveLength(0)
  })

  it('spends the soonest-expiring reset from the header, then reloads the list and shows the refreshed usage', async () => {
    const w = await mountTab()
    quotaAfter = structuredClone(REFRESHED)
    answer = (path) =>
      path === '/reset-credits/consume'
        ? { outcome: 'reset', windows_reset: 1, account_restored: true, usage_refreshed: true }
        : { available_count: 1, credits: [CREDITS.credits[1]] }
    await w.get('[data-testid="codex-reset-use-next"]').trigger('click')
    await flushPromises()
    expect(host.confirm).toHaveBeenCalledOnce()
    expect(calls.find((c) => c.path === '/reset-credits/consume')?.body).toEqual({ account_ids: [29], credit_id: 'soon' })
    expect(host.toast).toHaveBeenCalledWith('reset.done:{"n":1}', 'success')
    // The plugin already had the core query the upstream: only the snapshot is read.
    expect(host.api.get).toHaveBeenCalledWith('/accounts/29/quota')
    expect(w.get('[data-testid="codex-reset-count"]').text()).toBe('1')
    expect(w.get('.codex-reset-window').text()).toContain('0%')
    expect(w.text()).not.toContain('reset.fullHint')
    expect(w.find('[data-testid="codex-reset-usage-awaiting"]').exists()).toBe(false)
    // The host reloads the account (its row's status and usage).
    expect(w.emitted('changed')).toHaveLength(1)
  })

  it('lets a newer quota from the list replace the usage read after the reset', async () => {
    const w = await mountTab()
    quotaAfter = structuredClone(REFRESHED)
    answer = (path) =>
      path === '/reset-credits/consume'
        ? { outcome: 'reset', windows_reset: 1, account_restored: true, usage_refreshed: true }
        : { available_count: 1, credits: [CREDITS.credits[1]] }
    await w.get('[data-testid="codex-reset-use-next"]').trigger('click')
    await flushPromises()
    expect(w.get('.codex-reset-window').text()).toContain('0%')
    await w.setProps({ account: { id: 29, name: 'plus', quota: { windows: [{ key: '5h', utilization: 42, resets_at: '2026-11-10T17:00:00Z' }] } } })
    await flushPromises()
    expect(w.get('.codex-reset-window').text()).toContain('42%')
  })

  it('warns when the account stays disabled after the reset', async () => {
    const w = await mountTab()
    quotaAfter = structuredClone(REFRESHED)
    answer = (path) =>
      path === '/reset-credits/consume'
        ? { outcome: 'reset', windows_reset: 1, account_restored: false, usage_refreshed: true }
        : { available_count: 1, credits: [CREDITS.credits[1]] }
    await w.get('[data-testid="codex-reset-use-next"]').trigger('click')
    await flushPromises()
    expect(host.toast).toHaveBeenCalledWith('reset.doneNotRestored', 'warning')
    expect(w.emitted('changed')).toHaveLength(1)
  })

  it('marks the usage as awaiting the next request, with the reason, when the refresh failed', async () => {
    const w = await mountTab()
    answer = (path) =>
      path === '/reset-credits/consume'
        ? { outcome: 'reset', windows_reset: 1, account_restored: true, usage_refreshed: false, usage_error: 'auth_rejected: status 401' }
        : { available_count: 1, credits: [CREDITS.credits[1]] }
    await w.get('[data-testid="codex-reset-use-next"]').trigger('click')
    await flushPromises()
    expect(host.api.get).not.toHaveBeenCalled()
    expect(w.text()).not.toContain('reset.fullHint')
    expect(w.find('[data-testid="codex-reset-usage-awaiting"]').text()).toBe('reset.usageRefreshFailed:{"error":"auth_rejected: status 401"}')
  })

  it('awaits the next request for the usage when the refreshed snapshot cannot be read', async () => {
    const w = await mountTab()
    answer = (path) =>
      path === '/reset-credits/consume'
        ? { outcome: 'reset', windows_reset: 1, account_restored: true, usage_refreshed: true }
        : { available_count: 1, credits: [CREDITS.credits[1]] }
    await w.get('[data-testid="codex-reset-use-next"]').trigger('click')
    await flushPromises()
    expect(host.confirm).toHaveBeenCalledOnce()
    expect(calls.find((c) => c.path === '/reset-credits/consume')?.body).toEqual({ account_ids: [29], credit_id: 'soon' })
    expect(host.toast).toHaveBeenCalledWith('reset.done:{"n":1}', 'success')
    expect(w.text()).not.toContain('reset.fullHint')
    expect(w.find('[data-testid="codex-reset-usage-awaiting"]').text()).toBe('reset.usageAwaiting')
  })

  it('keeps the used-up usage when no window was reset', async () => {
    const w = await mountTab()
    answer = (path) =>
      path === '/reset-credits/consume' ? { outcome: 'already_redeemed', windows_reset: 0, account_restored: true } : structuredClone(CREDITS)
    await w.get('[data-testid="codex-reset-use-next"]').trigger('click')
    await flushPromises()
    expect(w.text()).toContain('reset.fullHint')
    expect(w.find('[data-testid="codex-reset-usage-awaiting"]').exists()).toBe(false)
  })

  it('shows a refusal that spent nothing as a warning', async () => {
    const w = await mountTab()
    answer = (path) =>
      path === '/reset-credits/consume'
        ? new ApiError(409, { code: 'nothing_to_reset', message: 'Nothing to reset / 无需重置' })
        : structuredClone(CREDITS)
    await w.findAll('[data-testid="codex-reset-credit"]')[1].get('button').trigger('click')
    await flushPromises()
    expect(calls.find((c) => c.path === '/reset-credits/consume')?.body).toEqual({ account_ids: [29], credit_id: 'never' })
    expect(host.toast).toHaveBeenCalledWith('Nothing to reset', 'warning')
    expect(w.emitted('changed')).toBeUndefined()
  })

  it('does not tell the host the account changed when the reset failed', async () => {
    const w = await mountTab()
    answer = (path) => (path === '/reset-credits/consume' ? new ApiError(502, { code: 'upstream_error', message: 'cannot reach ChatGPT' }) : structuredClone(CREDITS))
    await w.get('[data-testid="codex-reset-use-next"]').trigger('click')
    await flushPromises()
    expect(host.toast).toHaveBeenCalledWith('cannot reach ChatGPT', 'error')
    expect(w.emitted('changed')).toBeUndefined()
  })

  it('does not spend anything when the confirmation is declined', async () => {
    const w = await mountTab()
    host.confirm.mockResolvedValueOnce(false)
    await w.get('[data-testid="codex-reset-use-next"]').trigger('click')
    await flushPromises()
    expect(calls.some((c) => c.path === '/reset-credits/consume')).toBe(false)
    expect(w.emitted('changed')).toBeUndefined()
  })

  it('hides the buttons without the codex:reset permission', async () => {
    const w = await mountTab(false)
    expect(w.find('[data-testid="codex-reset-use-next"]').exists()).toBe(false)
    expect(w.findAll('[data-testid="codex-reset-credit"] button')).toHaveLength(0)
  })

  it('shows the empty state when the account has no reset', async () => {
    answer = () => ({ available_count: 0, credits: [] })
    const w = await mountTab()
    expect(w.text()).toContain('reset.emptyTitle')
    expect(w.get('[data-testid="codex-reset-use-next"]').attributes('disabled')).toBeDefined()
  })

  it('shows a failed load as an error, without the empty state or an empty list', async () => {
    answer = () => new ApiError(502, { code: 'upstream_error', message: 'ChatGPT unreachable / 无法连接 ChatGPT' })
    const w = await mountTab()
    expect(w.text()).toContain('ChatGPT unreachable')
    expect(w.text()).not.toContain('无法连接 ChatGPT')
    host.i18n.locale.value = 'zh'
    await flushPromises()
    expect(w.text()).toContain('无法连接 ChatGPT')
    expect(w.text()).not.toContain('ChatGPT unreachable')
    expect(w.text()).not.toContain('reset.emptyTitle')
    expect(w.find('.codex-reset-list').exists()).toBe(false)
  })

  it('fetches automation summary with include_history=true and renders policy card & recent history (up to 10 entries)', async () => {
    const history = Array.from({ length: 12 }, (_, i) => ({
      ts: 1700000000 + i * 60,
      kind: i === 0 ? 'reset_ok' : i === 1 ? 'credits_shielded' : 'reset_nothing',
      windows_reset: i === 0 ? 2 : undefined,
      remaining_days: i === 0 ? 4.5 : undefined,
      credits_balance: i === 1 ? '185.50' : undefined,
      detail: `entry-${i}`
    }))
    answer = (path) => {
      if (path === '/reset-credits/list') return structuredClone(CREDITS)
      if (path === '/subscription/summary') return { accounts: { '29': { plan: 'pro' } } }
      if (path === '/automation/summary') {
        return {
          defaults: { auto_reset_enabled: false, auto_reset_threshold_dir: 'gte', auto_reset_days: 3, auto_credits_enabled: false },
          accounts: {
            '29': {
              policy: resolveEffectivePolicy({ auto_reset_mode: 'on', auto_reset_threshold_dir: 'gte', auto_reset_days: 3, auto_credits_mode: 'off' }),
              credits: { has_credits: true, unlimited: false, balance: '185.50', updated_at: 1700000000 },
              history
            }
          }
        }
      }
      return new Error(`unexpected ${path}`)
    }

    const w = await mountTab(true, ['account:update'], true)
    expect(calls).toContainEqual({ path: '/automation/summary', body: { account_ids: [29], include_history: true } })

    const card = w.get('[data-testid="codex-automation-card"]')
    expect(card.get('[data-testid="codex-automation-reset-status"]').text()).toContain('automation.statusEnabled')
    expect(card.get('[data-testid="codex-automation-reset-status"]').text()).toContain('automation.sourceOverride')
    expect(card.get('[data-testid="codex-automation-credits-status"]').text()).toContain('automation.creditsStatusShielded')
    expect(card.get('[data-testid="codex-automation-credits-balance"]').text()).toBe('automation.creditsBalance:{"balance":"185.50"}')

    const histPanel = w.get('[data-testid="codex-auto-history"]')
    const items = histPanel.findAll('[data-testid="codex-auto-history-item"]')
    expect(items).toHaveLength(10)
    expect(items[0].attributes('data-kind')).toBe('reset_ok')
    expect(items[0].text()).toContain('automation.historyKindResetOk')
    expect(items[0].text()).toContain('entry-0')
    expect(items[1].attributes('data-kind')).toBe('credits_shielded')
    expect(items[1].text()).toContain('185.50')
  })

  it('shows a muted empty line when automation history has no entries', async () => {
    answer = (path) => {
      if (path === '/reset-credits/list') return structuredClone(CREDITS)
      if (path === '/subscription/summary') return { accounts: {} }
      if (path === '/automation/summary') {
        return {
          defaults: { auto_reset_enabled: false, auto_reset_threshold_dir: 'gte', auto_reset_days: 3, auto_credits_enabled: false },
          accounts: {
            '29': {
              policy: resolveEffectivePolicy({}),
              history: []
            }
          }
        }
      }
      return new Error(`unexpected ${path}`)
    }
    const w = await mountTab(true, ['account:update'], true)
    expect(w.get('[data-testid="codex-auto-history-empty"]').text()).toBe('automation.historyEmpty')
    expect(w.get('[data-testid="codex-automation-credits-balance"]').text()).toBe('automation.creditsUnknown')
  })
})
