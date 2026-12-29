import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ref } from 'vue'
import type { PluginHost } from '@sub2api/host'
import AntigravityAccountTab from './AntigravityAccountTab.vue'
import AntigravityIssueModal from './AntigravityIssueModal.vue'
import { subscriptionCache } from './caches'
import { accountIssues, setHost } from './host'

const locale = ref('zh')
let postSpy: ReturnType<typeof vi.fn>
let toastSpy: ReturnType<typeof vi.fn>
const wrappers: VueWrapper[] = []

function setupHost(perms: string[] = ['plugin.antigravity:antigravity:view', 'plugin.antigravity:antigravity:manage']) {
  const permSet = new Set(perms)
  postSpy = vi.fn()
  toastSpy = vi.fn()
  const unused = vi.fn()
  setHost({
    t: (k: string, params?: Record<string, unknown>) =>
      params ? `${k}:${JSON.stringify(params)}` : k,
    toast: toastSpy,
    i18n: {
      locale,
      formatDateTime: (v: unknown) => `at ${v}`,
      t: (k: string) => k,
      text: (v: unknown) => String(v ?? '')
    },
    // As the console: the granted keys are the core's, can() adds the prefix of the plugin.
    permissions: { has: (p: string) => permSet.has(p) },
    can: (p: string) => permSet.has(`plugin.antigravity:${p}`),
    pluginApi: { get: unused, post: postSpy, put: unused, patch: unused, delete: unused }
  } as unknown as PluginHost)
}

beforeEach(() => {
  locale.value = 'zh'
  subscriptionCache.clear()
  accountIssues.clear()
  setupHost()
})

afterEach(() => {
  while (wrappers.length) {
    wrappers.pop()?.unmount()
  }
  subscriptionCache.clear()
  accountIssues.clear()
  setHost(null)
})

describe('AntigravityIssueModal', () => {
  it('validates HTTPS verify_url, runs POST /issue/probe, toasts and emits changed when restored: true', async () => {
    postSpy.mockImplementation(async (path: string, body: any) => {
      if (path === '/issue/summary') {
        expect(body).toEqual({ account_ids: [55] })
        return {
          accounts: {
            '55': {
              code: 'verification_required',
              message: 'Google verification required / 需要完成 Google 二次验证',
              verify_url: 'https://accounts.google.com/signin/continue?flowName=GlifWebSignIn'
            }
          }
        }
      }
      if (path === '/account/remote') {
        return { reachable: true, account: { id: 55, status: 'verification_required' } }
      }
      if (path === '/issue/probe') {
        expect(body).toEqual({ account_id: 55 })
        return {
          restored: true,
          status: 'active',
          issue: null,
          probe: {
            ok: true,
            model: 'gemini-2.5-flash',
            response_model: 'gemini-2.5-flash',
            latency_ms: 312
          },
          message: 'probe passed and account restored to active'
        }
      }
      throw new Error(`unexpected ${path}`)
    })

    const w = mount(AntigravityIssueModal, {
      props: {
        open: true,
        account: { id: 55, name: 'agy-pro-55', status: 'auto_disabled' }
      },
      global: { stubs: { teleport: true } }
    })
    wrappers.push(w)
    await flushPromises()

    expect(w.get('[data-testid="antigravity-issue-detail"]').text()).toContain('需要完成 Google 二次验证')
    expect(w.get('[data-testid="antigravity-issue-detail-link"]').attributes('href')).toBe(
      'https://accounts.google.com/signin/continue?flowName=GlifWebSignIn'
    )

    await w.get('[data-testid="antigravity-issue-probe-btn"]').trigger('click')
    await flushPromises()

    expect(toastSpy).toHaveBeenCalledWith('issueModal.restoredToast', 'success')
    expect(w.emitted('changed')).toHaveLength(1)
    expect(accountIssues.of(55)).toBeNull()
    expect(w.get('[data-testid="antigravity-issue-restored"]').text()).toContain('312')
  })

  it('blocks non-HTTPS verify_url / appeal_url via safeExternalUrl and handles manual-disabled and failed probes', async () => {
    let probeReply: any = {
      restored: false,
      status: 'auto_disabled',
      issue: {
        code: 'verification_required',
        message: 'Still locked / 仍需二次验证',
        verify_url: 'https://accounts.google.com/v3/signin/challenge'
      },
      probe: {
        ok: false,
        error_code: 'verification_required',
        message: 'Still locked / 仍需二次验证',
        verify_url: 'https://accounts.google.com/v3/signin/challenge'
      },
      message: 'Still locked / 仍需二次验证'
    }

    postSpy.mockImplementation(async (path: string) => {
      if (path === '/issue/summary') {
        return {
          accounts: {
            '66': {
              code: 'verification_required',
              message: 'Verify / 验证',
              verify_url: 'http://insecure.example.com/phish'
            }
          }
        }
      }
      if (path === '/account/remote') return { reachable: false }
      if (path === '/issue/probe') return probeReply
      throw new Error(`unexpected ${path}`)
    })

    const w = mount(AntigravityIssueModal, {
      props: {
        open: true,
        account: { id: 66, name: 'agy-66', status: 'disabled' }
      },
      global: { stubs: { teleport: true } }
    })
    wrappers.push(w)
    await flushPromises()

    // Plain http:// link MUST be rejected
    expect(w.find('[data-testid="antigravity-issue-detail-link"]').exists()).toBe(false)
    expect(w.find('[data-testid="antigravity-issue-detail-no-url"]').exists()).toBe(true)

    // Probe fails with updated HTTPS verify_url -> updates link without emitting changed
    await w.get('[data-testid="antigravity-issue-probe-btn"]').trigger('click')
    await flushPromises()
    expect(w.emitted('changed')).toBeUndefined()
    expect(w.get('[data-testid="antigravity-issue-probe-failed"]').text()).toContain('仍需二次验证')
    expect(w.get('[data-testid="antigravity-issue-detail-link"]').attributes('href')).toBe(
      'https://accounts.google.com/v3/signin/challenge'
    )

    // Next probe succeeds while account is manually disabled by admin
    probeReply = {
      restored: false,
      status: 'disabled',
      issue: null,
      probe: { ok: true, model: 'gemini-2.5-flash', latency_ms: 190 },
      message: 'probe passed; account remains manually disabled'
    }
    await w.get('[data-testid="antigravity-issue-probe-btn"]').trigger('click')
    await flushPromises()
    expect(w.emitted('changed')).toHaveLength(1)
    expect(w.find('[data-testid="antigravity-issue-manual-disabled"]').exists()).toBe(true)
  })

  it('shows friendly empty state when account has no issue and allows manual health probe', async () => {
    postSpy.mockImplementation(async (path: string) => {
      if (path === '/issue/summary') return { accounts: {} }
      if (path === '/account/remote') return { reachable: true, account: { id: 70, status: 'active' } }
      if (path === '/issue/probe') {
        return {
          restored: false,
          status: 'active',
          issue: null,
          probe: { ok: true, model: 'gemini-2.5-flash', latency_ms: 145 },
          message: 'ok'
        }
      }
      throw new Error(`unexpected ${path}`)
    })

    const w = mount(AntigravityIssueModal, {
      props: {
        open: true,
        account: { id: 70, name: 'healthy-70', status: 'active' }
      },
      global: { stubs: { teleport: true } }
    })
    wrappers.push(w)
    await flushPromises()

    expect(w.find('[data-testid="antigravity-issue-empty"]').exists()).toBe(true)
    await w.get('[data-testid="antigravity-issue-manual-probe-btn"]').trigger('click')
    await flushPromises()
    expect(w.get('[data-testid="antigravity-issue-probe-ok"]').text()).toContain('145')
  })
})

describe('AntigravityAccountTab', () => {
  it('renders project_id, egress IP / /24 / ASN health report, Google One family group, and inline probe recovery', async () => {
    let restored = false
    postSpy.mockImplementation(async (path: string) => {
      if (path === '/account/remote') {
        return {
          reachable: true,
          account: {
            id: 90,
            remote_account_id: 90,
            email: 'pro90@example.com',
            plan_type: 'ultra',
            plan_label: 'Google AI Ultra',
            project_id: 'cloudaicompanion-ultra-90',
            key_prefix: 'agh_ak_90xx',
            proxy_display: 'socks5://198.51.100.20:1080',
            status: restored ? 'active' : 'verification_required',
            session_active: true,
            total_requests: 128,
            quota: {
              windows: [
                { key: '5h', used_percent: 22 },
                { key: '7d', used_percent: 48 }
              ]
            },
            egress: {
              ip: '198.51.100.20',
              subnet24: '198.51.100.0/24',
              subnet_peers: [91, 92],
              asn_label: 'AS7922 Comcast Cable',
              asn_kind: 'isp',
              asn_risk: 'low',
              verdict: 'warn',
              country: 'US',
              region: 'CA',
              city: 'San Jose',
              warnings: ['Shares /24 subnet 198.51.100.0/24 with 2 account(s) / 与 2 个账号共享同一 /24 子网']
            },
            family_group: {
              has_banned_peer: true,
              peer_ids: [91],
              peer_emails: ['peer91@example.com'],
              banned_peer_ids: [91],
              reset_at: '2027-01-05T00:00:00Z',
              message: 'Contains a banned peer / 存在已封禁关联账号'
            }
          }
        }
      }
      if (path === '/issue/summary') {
        return {
          accounts: restored
            ? {}
            : {
                '90': {
                  code: 'verification_required',
                  message: 'Complete Google challenge / 请完成 Google 验证',
                  verify_url: 'https://accounts.google.com/signin/v2/challenge'
                }
              }
        }
      }
      if (path === '/issue/probe') {
        restored = true
        return {
          restored: true,
          status: 'active',
          issue: null,
          probe: { ok: true, model: 'gemini-2.5-flash', latency_ms: 210 },
          message: 'restored'
        }
      }
      throw new Error(`unexpected ${path}`)
    })

    const w = mount(AntigravityAccountTab, {
      props: { account: { id: 90, name: 'ultra-90', status: 'auto_disabled' } }
    })
    wrappers.push(w)
    await flushPromises()

    expect(w.get('[data-testid="antigravity-tab-project-id"]').text()).toContain('cloudaicompanion-ultra-90')
    expect(w.get('[data-testid="antigravity-tab-egress"]').text()).toContain('198.51.100.20')
    expect(w.get('[data-testid="antigravity-tab-subnet"]').text()).toBe('198.51.100.0/24')
    expect(w.get('[data-testid="antigravity-tab-subnet-peers"]').text()).toContain('2')
    expect(w.get('[data-testid="antigravity-tab-egress-warnings"]').text()).toBe(
      '与 2 个账号共享同一 /24 子网'
    )
    expect(w.get('[data-testid="antigravity-tab-asn-kind"]').text()).toBe('egress.kind.isp · egress.risk.low')
    expect(w.get('[data-testid="antigravity-tab-family-status"]').text()).toBe('tab.familyBannedPeer')
    const familyText = w.get('[data-testid="antigravity-tab-family"]').text()
    expect(familyText).toContain('peer91@example.com')
    expect(familyText).toContain('at 2027-01-05T00:00:00Z')
    expect(familyText).toContain('存在已封禁关联账号')
    expect(familyText).not.toContain('Contains a banned peer')
    expect(w.get('[data-testid="antigravity-tab-issue-link"]').attributes('href')).toBe(
      'https://accounts.google.com/signin/v2/challenge'
    )

    // Trigger inline recovery probe
    await w.get('[data-testid="antigravity-tab-probe-btn"]').trigger('click')
    await flushPromises()

    expect(toastSpy).toHaveBeenCalledWith('issueModal.restoredToast', 'success')
    expect(w.emitted('changed')).toHaveLength(1)
    expect(w.find('[data-testid="antigravity-tab-issue"]').exists()).toBe(false)
  })

  it('shows a verification without a page and hides the recovery without antigravity:manage', async () => {
    const answer = async (path: string) => {
      if (path === '/issue/summary') return { accounts: {} }
      if (path === '/account/remote') {
        return { reachable: true, account: { id: 95, status: 'error', status_reason: 'verification_required: VALIDATION_REQUIRED' } }
      }
      throw new Error(`unexpected ${path}`)
    }
    for (const [perms, allowed] of [
      [['plugin.antigravity:antigravity:manage'], true],
      [['plugin:manage', 'plugin.antigravity:antigravity:view'], false]
    ] as const) {
      setupHost([...perms])
      postSpy.mockImplementation(answer)
      const w = mount(AntigravityAccountTab, { props: { account: { id: 95, status: 'auto_disabled' } } })
      wrappers.push(w)
      await flushPromises()
      expect(w.get('[data-testid="antigravity-tab-issue"]').text()).toContain('issue.verifyTitle')
      expect(w.find('[data-testid="antigravity-tab-probe-btn"]').exists()).toBe(allowed)
      expect(w.find('[data-testid="antigravity-tab-open-modal"]').exists()).toBe(allowed)
    }
  })

  it('offers a plain probe, not a finished verification, for a refused proxy', async () => {
    postSpy.mockImplementation(async (path: string) =>
      path === '/issue/summary' ? { accounts: { '96': { code: 'proxy_sync_rejected', message: 'refused / 被拒绝' } } } : { reachable: false }
    )
    const w = mount(AntigravityAccountTab, { props: { account: { id: 96, status: 'active' } } })
    wrappers.push(w)
    await flushPromises()
    expect(w.get('[data-testid="antigravity-tab-issue"]').text()).toContain('issue.proxyTitle')
    expect(w.find('[data-testid="antigravity-tab-probe-btn"]').exists()).toBe(false)
    expect(w.find('[data-testid="antigravity-tab-manual-probe"]').exists()).toBe(true)
  })

  it('drops the answers for an account it no longer shows', async () => {
    const pending: Array<(v: unknown) => void> = []
    postSpy.mockImplementation((path: string, body: any) => {
      if (path === '/issue/summary') return Promise.resolve({ accounts: {} })
      if (body.account_id === 1) return new Promise((resolve) => pending.push(resolve))
      return Promise.resolve({ reachable: true, account: { id: 2, email: 'two@example.com' } })
    })
    const w = mount(AntigravityAccountTab, { props: { account: { id: 1 } } })
    wrappers.push(w)
    await w.setProps({ account: { id: 2 } })
    await flushPromises()
    pending.forEach((resolve) => resolve({ reachable: true, account: { id: 1, email: 'one@example.com' } }))
    await flushPromises()
    expect(w.text()).toContain('two@example.com')
    expect(w.text()).not.toContain('one@example.com')
    expect(subscriptionCache.get(1)).toBeUndefined()
  })
})
