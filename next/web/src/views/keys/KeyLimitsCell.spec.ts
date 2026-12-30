import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { i18n } from '@/i18n'
import type { ApiKey } from '@/api/types'
import KeyLimitsCell from './KeyLimitsCell.vue'
import { capsBody, capsForm } from './keyLimits'
import { apiKey, openCard, texts } from './testing/cells'

enableAutoUnmount(afterEach)
beforeEach(() => {
  i18n.global.locale.value = 'zh'
})
const render = (k: Partial<ApiKey>) => mount(KeyLimitsCell, { props: { apiKey: apiKey(k) }, global: { plugins: [i18n] }, attachTo: document.body })
type Cell = ReturnType<typeof render>
const pills = (w: Cell) => w.findAll('[data-limit]').map(p => [p.attributes('data-limit'), p.text()])
/** The rows of the hover card, cell by cell. */
const table = async (w: Cell) => {
  const card = await openCard(w, '[data-testid="key-limits"]', 'key-limits-detail')
  return [...card.querySelectorAll('tr')].map(r => texts(r, 'th, td'))
}
const PAST = '2020-01-01T00:00:00Z'

describe('API key limits cell', () => {
  it('shows concurrency, RPM and TPM in that order, the uncapped ones with their live use', () => {
    const w = render({ rpm_limit: 60, tpm_limit: 0, max_concurrency: 2, live: { rpm: 51, tpm: 900, concurrency: 1 } })
    expect(pills(w)).toEqual([['concurrency', '1/2'], ['rpm', '51/60'], ['tpm', '900']])
    expect(w.get('[data-limit="rpm"]').classes()).toContain('ring-warning-500/60')
  })

  it('shows the traffic of a key that caps nothing, and faded zeros while it is idle', () => {
    expect(pills(render({ live: { rpm: 18, tpm: 42_600, concurrency: 2 } })).map(p => p[1])).toEqual(['2', '18', '42.6K'])
    const idle = render({ live: { rpm: 0, tpm: 0, concurrency: 0 } })
    expect(pills(idle).map(p => p[1])).toEqual(['0', '0', '0'])
    expect(idle.findAll('.opacity-60')).toHaveLength(3)
  })

  it('shows — and never 0 when the live use was not reported', async () => {
    const w = render({ tpm_limit: 200_000 })
    expect(pills(w).map(p => p[1])).toEqual(['—', '—', '—/200K'])
    expect((await table(w))[3]).toEqual(['TPM', '—', '200,000', '—'])
  })

  it('mutes a key that is switched off or expired, not one whose quota is used up', () => {
    const busy = { rpm_limit: 60, live: { rpm: 60, tpm: 0, concurrency: 0 } }
    for (const k of [{ status: 'disabled' }, { expires_at: PAST }]) {
      const w = render({ ...busy, ...k })
      expect(w.find('.opacity-50').exists()).toBe(true)
      expect(w.html()).not.toContain('danger')
    }
    const spent = render({ ...busy, quota_limit: '5', quota_used: '5' })
    expect(spent.find('.opacity-50').exists()).toBe(false)
    expect(spent.get('[data-limit="rpm"]').classes()).toContain('ring-danger-500/60')
  })

  it('spells the figures out in the hover card, with what being at the cap means', async () => {
    const w = render({ rpm_limit: 60, tpm_limit: 200_000, live: { rpm: 60, tpm: 164_000, concurrency: 4 } })
    expect(await table(w)).toEqual([
      ['指标', '当前实时', '限制上限', '状态 / 占比'],
      ['并发', '4', '不限', '—'],
      ['RPM', '60', '60', '100% · 已达上限 · 新请求返回 429'],
      ['TPM', '164,000', '200,000', '82% · 接近上限']
    ])
    expect(document.querySelector('[data-testid="key-limits-detail"]')!.textContent).toContain('近 60 秒滚动统计')
  })

  it('gives a muted key its share without the 429 notice: it takes no requests', async () => {
    expect((await table(render({ status: 'disabled', rpm_limit: 60, live: { rpm: 60, tpm: 0, concurrency: 0 } })))[2]).toEqual(['RPM', '60', '60', '100%'])
  })
})

describe('API key limits form', () => {
  it('shows unlimited caps empty and sends empty fields as 0', () => {
    expect(capsForm({ rpm_limit: 0, tpm_limit: 5, max_concurrency: 0, quota_limit: '12.5' })).toEqual({
      rpm_limit: null,
      tpm_limit: 5,
      max_concurrency: null,
      quota_limit: 12.5
    })
    expect(capsForm({ quota_limit: '0' }).quota_limit).toBeNull()
    expect(capsBody({ rpm_limit: null, tpm_limit: 5, max_concurrency: 3, quota_limit: null })).toEqual({
      rpm_limit: 0,
      tpm_limit: 5,
      max_concurrency: 3,
      quota_limit: 0
    })
  })
})
