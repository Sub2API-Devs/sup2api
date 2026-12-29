import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { ref } from 'vue'
import type { PluginHost } from '@sub2api/host'
import AntigravityIssueBadge from './AntigravityIssueBadge.vue'
import AntigravityPlanBadge from './AntigravityPlanBadge.vue'
import { egressAlertOf, issueCache, setCachedAccountIssue, subscriptionCache } from './caches'
import { setHost } from './host'

const locale = ref('zh')
let postSpy: ReturnType<typeof vi.fn>
let grantedPermissions: Set<string>

function setupHost(perms: string[] = ['plugin.antigravity:antigravity:view', 'plugin.antigravity:antigravity:manage']) {
  grantedPermissions = new Set(perms)
  postSpy = vi.fn()
  const unused = vi.fn()
  setHost({
    t: (k: string, params?: Record<string, unknown>) =>
      params ? `${k}:${JSON.stringify(params)}` : k,
    i18n: {
      locale,
      formatDateTime: (v: unknown) => String(v ?? ''),
      t: (k: string) => k,
      text: (v: unknown) => String(v ?? '')
    },
    // As the console: the granted keys are the core's, can() adds the prefix of the plugin.
    permissions: { has: (p: string) => grantedPermissions.has(p) },
    can: (p: string) => grantedPermissions.has(`plugin.antigravity:${p}`),
    pluginApi: { get: unused, post: postSpy, put: unused, patch: unused, delete: unused }
  } as unknown as PluginHost)
}

beforeEach(() => {
  locale.value = 'zh'
  subscriptionCache.invalidate()
  issueCache.invalidate()
  setupHost()
})

afterEach(() => {
  subscriptionCache.invalidate()
  issueCache.invalidate()
  setHost(null)
})

describe('AntigravityPlanBadge', () => {
  it('batches /subscription/summary requests and renders Ultra / Pro / Free plus egress and family warnings', async () => {
    postSpy.mockImplementation(async (path: string, body: { account_ids: number[] }) => {
      expect(path).toBe('/subscription/summary')
      expect(body.account_ids.slice().sort()).toEqual([1, 2, 3])
      return {
        accounts: {
          '1': {
            plan_type: 'ultra',
            plan_label: 'Google AI Ultra',
            project_id: 'proj-ultra',
            egress: { ip: '198.51.100.8', asn_kind: 'isp', asn_risk: 'low', verdict: 'clean' }
          },
          '2': {
            plan_type: 'pro',
            egress: { ip: '203.0.113.10', asn_kind: 'idc', asn_risk: 'high', verdict: 'warn' },
            family_group: { has_banned_peer: true, peer_ids: [8], banned_peer_ids: [8] }
          },
          '3': {
            plan_type: 'free',
            project_id: 'proj-free',
            egress: { ip: '192.0.2.4', asn_kind: 'rotating', asn_risk: 'high', asn_label: 'Rotating Proxy Gateway / 动态轮换代理网关', verdict: 'warn' },
            family_group: { has_banned_peer: false, peer_ids: [4, 5], severity: 'warn', message: 'Shared family / 共享家庭组' }
          }
        }
      }
    })

    const w1 = mount(AntigravityPlanBadge, { props: { account: { id: 1 } } })
    const w2 = mount(AntigravityPlanBadge, { props: { account: { id: 2 } } })
    const w3 = mount(AntigravityPlanBadge, { props: { account: { id: 3 } } })

    await flushPromises()
    expect(postSpy).toHaveBeenCalledTimes(1)

    expect(w1.get('[data-testid="antigravity-plan-name"]').text()).toBe('Ultra')
    expect(w1.find('[data-testid="antigravity-egress-badge"]').exists()).toBe(false)
    expect(w1.find('[data-testid="antigravity-family-badge"]').exists()).toBe(false)

    expect(w2.get('[data-testid="antigravity-plan-name"]').text()).toBe('Pro')
    expect(w2.get('[data-testid="antigravity-egress-badge"]').text()).toBe('egress.badgeDatacenter')
    expect(w2.get('[data-testid="antigravity-family-badge"]').text()).toBe('family.badgeBanned')

    expect(w3.get('[data-testid="antigravity-plan-name"]').text()).toBe('Free')
    expect(w3.get('[data-testid="antigravity-family-badge"]').text()).toContain('family.badgePeers')
    // A rotating proxy gateway is not a data center.
    expect(w3.get('[data-testid="antigravity-egress-badge"]').text()).toBe('egress.badgeRotating')
    const title = w3.get('[data-testid="antigravity-plan-badge"]').attributes('title')
    expect(title).toContain('plan.project:{"id":"proj-free"}')
    expect(title).toContain('plan.egress:{"ip":"192.0.2.4 (动态轮换代理网关)"}')
    expect(title).toContain('共享家庭组')
    expect(title).not.toContain('Shared family')

    w1.unmount()
    w2.unmount()
    w3.unmount()
  })
})

describe('AntigravityIssueBadge', () => {
  it('batches /issue/summary and distinguishes disabled vs active hint states for verification_required and account_banned', async () => {
    postSpy.mockImplementation(async (path: string, body: { account_ids: number[] }) => {
      expect(path).toBe('/issue/summary')
      expect(body.account_ids.slice().sort()).toEqual([10, 11, 12, 13])
      return {
        accounts: {
          '10': {
            code: 'verification_required',
            message: 'Verify required / 需要验证',
            verify_url: 'https://accounts.google.com/signin/continue'
          },
          '11': {
            code: 'verification_required',
            message: 'Verify hint / 验证提示'
          },
          '12': {
            code: 'account_banned',
            message: 'Suspended / 账号已停权',
            appeal_url: 'https://support.google.com/accounts/contact/disabled2'
          }
        }
      }
    })

    const wVerifyDisabled = mount(AntigravityIssueBadge, {
      props: { account: { id: 10, status: 'auto_disabled' } }
    })
    const wVerifyActive = mount(AntigravityIssueBadge, {
      props: { account: { id: 11, status: 'active' } }
    })
    const wBannedDisabled = mount(AntigravityIssueBadge, {
      props: { account: { id: 12, status: 'disabled' } }
    })
    const wHealthy = mount(AntigravityIssueBadge, {
      props: { account: { id: 13, status: 'active' } }
    })

    await flushPromises()
    expect(postSpy).toHaveBeenCalledTimes(1)

    expect(wVerifyDisabled.get('[data-testid="antigravity-issue-badge"]').attributes('data-state')).toBe('disabled')
    expect(wVerifyDisabled.text()).toContain('issue.badgeVerify')

    expect(wVerifyActive.get('[data-testid="antigravity-issue-badge"]').attributes('data-state')).toBe('hint')
    expect(wVerifyActive.text()).toContain('issue.badgeVerifyHint')

    expect(wBannedDisabled.get('[data-testid="antigravity-issue-badge"]').attributes('data-state')).toBe('disabled')
    expect(wBannedDisabled.text()).toContain('issue.badgeBanned')

    expect(wHealthy.find('[data-testid="antigravity-issue-badge"]').exists()).toBe(false)

    // Clearing cached issue immediately removes the badge
    setCachedAccountIssue(10, null)
    await wVerifyDisabled.vm.$nextTick()
    expect(wVerifyDisabled.find('[data-testid="antigravity-issue-badge"]').exists()).toBe(false)

    wVerifyDisabled.unmount()
    wVerifyActive.unmount()
    wBannedDisabled.unmount()
    wHealthy.unmount()
  })

  it('offers the recovery to antigravity:manage only', async () => {
    const badge = async (perms: string[]) => {
      issueCache.invalidate()
      setupHost(perms)
      postSpy.mockResolvedValue({ accounts: { '20': { code: 'verification_required' } } })
      const w = mount(AntigravityIssueBadge, { props: { account: { id: 20, status: 'auto_disabled' } } })
      await flushPromises()
      const found = {
        trigger: w.find('[data-testid="antigravity-issue-trigger"]').exists(),
        plain: w.find('[data-testid="antigravity-issue-static"]').exists()
      }
      w.unmount()
      return found
    }
    expect(await badge(['plugin.antigravity:antigravity:manage'])).toEqual({ trigger: true, plain: false })
    // The core's permission to manage plugins would only get a 403 from the plugin.
    expect(await badge(['plugin:manage', 'plugin.antigravity:antigravity:view'])).toEqual({ trigger: false, plain: true })
  })
})

describe('egressAlertOf', () => {
  it.each([
    [{ asn_kind: 'isp', asn_risk: 'low', verdict: 'clean' }, null],
    [{ asn_kind: 'commercial', asn_risk: 'low', verdict: 'clean' }, null],
    [{ asn_kind: 'idc', asn_risk: 'high', verdict: 'warn' }, { tone: 'danger', kind: 'datacenter' }],
    [{ asn_kind: 'rotating', asn_risk: 'high', verdict: 'warn' }, { tone: 'warning', kind: 'rotating' }],
    [{ asn_kind: 'rotating', asn_risk: 'high', verdict: 'blocked' }, { tone: 'danger', kind: 'rotating' }],
    [{ asn_kind: 'isp', asn_risk: 'low', verdict: 'blocked' }, { tone: 'danger', kind: 'risk' }],
    [{ asn_kind: 'isp', asn_risk: 'low', verdict: 'warn' }, { tone: 'warning', kind: 'risk' }],
    [{ asn_kind: 'rotating', tainted_by: '#3 (TOS_VIOLATION)', verdict: 'warn' }, { tone: 'danger', kind: 'tainted' }]
  ])('%o -> %o', (egress, want) => {
    expect(egressAlertOf(egress)).toEqual(want)
  })
})
