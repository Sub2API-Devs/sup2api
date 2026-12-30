import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { SProgress } from '@sub2api/ui'
import { i18n } from '@/i18n'
import type { ApiKey, UsageSummaryRow } from '@/api/types'
import KeyQuotaCell from './KeyQuotaCell.vue'
import type { KeyUsage } from './keyUsage'
import { apiKey, openCard, texts } from './testing/cells'

enableAutoUnmount(afterEach)
beforeEach(() => {
  i18n.global.locale.value = 'zh'
})
const row = (total_cost: string, requests: number) => ({ key: '1', total_cost, requests }) as UsageSummaryRow
const USAGE: KeyUsage = { today: row('0.68', 14), last30d: row('8.42', 1210) }
const render = (k: Partial<ApiKey>, usage?: KeyUsage) =>
  mount(KeyQuotaCell, { props: { apiKey: apiKey(k), usage }, global: { plugins: [i18n] }, attachTo: document.body })
type Cell = ReturnType<typeof render>
const compact = (s: string) => s.replace(/\s+/g, '')
const figures = (w: Cell) => compact(w.get('[data-testid="key-quota-figures"]').text())
const percent = (w: Cell) => w.get('[data-testid="key-quota-percent"]')
const bar = (w: Cell) => w.findComponent(SProgress)
const lines = (w: Cell) => w.findAll('[data-testid="key-usage"] > span').map(l => compact(l.text()))
/** The hover card as label → figure. */
const card = async (w: Cell) => {
  const el = await openCard(w, 'button, [tabindex="0"]', 'key-quota-detail')
  const values = texts(el, 'dd')
  return Object.fromEntries(texts(el, 'dt').map((l, i) => [l, values[i]]))
}

describe('API key quota cell with a quota', () => {
  it('shows used / limit over a bar that fills up, the tone rising with it', () => {
    const cases = [['0', '0%', 'primary'], ['12.4', '62%', 'primary'], ['16', '80%', 'warning'], ['19.99', '99%', 'warning']] as const
    for (const [used, share, tone] of cases) {
      const w = render({ quota_limit: '20', quota_used: used })
      expect(figures(w)).toBe(`$${Number(used).toFixed(2)}/$20.00`)
      expect(percent(w).text()).toBe(share)
      expect(bar(w).props()).toMatchObject({ value: Number(used), max: 20, tone })
      expect(w.find('.text-red-600').exists()).toBe(false)
    }
    expect(percent(render({ quota_limit: '20', quota_used: '16' })).classes()).toContain('text-warning-700')
  })

  it('shows a used-up quota in red over a full bar, also when the charges passed it', () => {
    for (const [used, share] of [['5', '100%'], ['5.42', '108%']]) {
      const w = render({ quota_limit: '5', quota_used: used })
      expect(w.get('.text-red-600').text()).toBe(`$${Number(used).toFixed(2)}`)
      expect(percent(w).text()).toBe(share)
      expect(percent(w).classes()).toContain('text-danger-700')
      expect(bar(w).props()).toMatchObject({ value: 5, max: 5, tone: 'danger' })
    }
  })

  it('adds the usage of today, the rest in the hover card, and opens the drawer on a click', async () => {
    const w = render({ quota_limit: '20', quota_used: '17.3' }, USAGE)
    expect(lines(w)).toEqual(['今日$0.68·14次'])
    expect(await card(w)).toEqual({ 已用额度: '$17.30 / $20.00', 剩余额度: '$2.70', 今日: '$0.68 · 14 次', '近 30 天': '$8.42 · 1,210 次' })
    await w.get('[data-testid="open-key-usage"]').trigger('click')
    expect(w.emitted('open')).toHaveLength(1)
  })

  it('shows the quota alone, with nothing to open, to who may not read usage', async () => {
    const w = render({ quota_limit: '20', quota_used: '17.3' })
    expect(w.find('[data-testid="key-usage"]').exists()).toBe(false)
    expect(w.find('button').exists()).toBe(false)
    expect(await card(w)).toEqual({ 已用额度: '$17.30 / $20.00', 剩余额度: '$2.70' })
    await w.get('[tabindex="0"]').trigger('click')
    expect(w.emitted('open')).toBeUndefined()
  })
})

describe('API key quota cell without a quota', () => {
  it('shows the usage of today and the last 30 days, no bar and no "unlimited" chip', async () => {
    const w = render({ quota_limit: '0', quota_used: '3.2' }, USAGE)
    expect(lines(w)).toEqual(['今日$0.68·14次', '近30天$8.42·1,210次'])
    expect(bar(w).exists()).toBe(false)
    expect(w.text()).not.toContain('无限额度')
    expect(await card(w)).toMatchObject({ 额度: '无限制', 已累计计费: '$3.20' })
    expect(document.querySelector('[data-testid="key-quota-detail"]')!.textContent).toContain('点击查看用量明细')
    await w.get('[data-testid="open-key-usage"]').trigger('click')
    expect(w.emitted('open')).toHaveLength(1)
  })

  it('shortens a large count in the cell, not in the hover card', async () => {
    const w = render({}, { today: row('1', 9999), last30d: row('86.4', 40_210) })
    expect(lines(w)).toEqual(['今日$1.00·9,999次', '近30天$86.40·40.2K次'])
    expect(await card(w)).toMatchObject({ '近 30 天': '$86.40 · 40,210 次' })
  })

  it('shows an unused key as $0.00', () => {
    expect(lines(render({}, {}))).toEqual(['今日$0.00·0次', '近30天$0.00·0次'])
  })

  it('falls back to an "unlimited" chip for who may not read usage, the charges in the hover card', async () => {
    const w = render({ quota_used: '3.2' })
    expect(w.text()).toBe('无限额度')
    expect(await card(w)).toEqual({ 额度: '无限制', 已累计计费: '$3.20' })
  })
})
