import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { Monitor } from '@element-plus/icons-vue'
import ElementPlus from 'element-plus'
import { kit } from '../testing/kit'
import { listShippedSources } from '../testing/sources'
import ExternalLink from './ExternalLink.vue'
import QuotaBar from './QuotaBar.vue'
import StatCards, { type StatCard } from './StatCards.vue'

const global = { plugins: [ElementPlus, kit] }

describe('ExternalLink', () => {
  it('renders an https address as a new-tab link and any other as plain text', () => {
    const render = (url: string) => mount(ExternalLink, { props: { url, label: 'Go' }, global })
    expect(render('https://example.com/v').get('a').attributes()).toMatchObject({
      href: 'https://example.com/v',
      target: '_blank',
      rel: 'noopener noreferrer'
    })
    const unsafe = render('javascript:alert(1)')
    expect(unsafe.find('a').exists()).toBe(false)
    expect(unsafe.text()).toBe('链接无效或不安全，已拦截')
    expect(unsafe.html()).not.toContain('javascript')
  })

  it('is the only way to open a new tab', () => {
    const users = listShippedSources().filter(({ code }) => /_blank|window\.open/.test(code))
    expect(users.map((file) => file.path)).toEqual(['src/components/ExternalLink.vue'])
  })
})

describe('QuotaBar', () => {
  const render = (props: InstanceType<typeof QuotaBar>['$props']) => mount(QuotaBar, { props, global })

  it('says whether the percentage is used or left, in both languages', () => {
    const texts = () =>
      (['used', 'remaining'] as const).map((mode) => render({ label: '5h', used: 12.54, mode }).get('.cxh-quota-share').text())
    expect(texts()).toEqual(['已用 12.5%', '剩余 87.5%'])
    kit.preferences.setLocale('en')
    expect(texts()).toEqual(['12.5% used', '87.5% left'])
  })

  it.each([
    ['used', 79, 79, 'ok'],
    ['used', 80, 80, 'warn'],
    ['used', 130, 100, 'danger'],
    ['remaining', 79, 21, 'ok'],
    ['remaining', 97, 3, 'danger']
  ] as const)('shows %s of %d%% used as %d%% in the colour %s', (mode, used, percentage, level) => {
    const bar = render({ label: '7d', used, mode }).getComponent({ name: 'ElProgress' })
    expect(bar.props()).toMatchObject({ percentage, color: `var(--cxh-quota-${level})` })
  })

  it('shows an unknown quota as unknown, not as unused', () => {
    const bar = render({ label: '7d', used: null, resetsAt: 'nonsense' })
    expect(bar.text()).toBe('7d—')
    expect(bar.attributes('title')).toBe('7d: 额度未知')
  })

  it('tells when it resets', () => {
    vi.useFakeTimers({ now: Date.parse('2026-12-29T00:00:00Z') })
    const later = render({ label: '7d', used: 1, resetsAt: '2026-12-31T04:00:00Z' })
    const past = render({ label: '7d', used: 1, resetsAt: '2026-12-28T00:00:00Z' })
    vi.useRealTimers()
    expect(later.attributes('title')).toBe('7d: 已用 1% · 2d 4h 后重置')
    expect(past.get('.cxh-quota-reset').text()).toBe('即将重置')
  })
})

it('StatCards shows a value once it is known', async () => {
  const card = (key: string, value?: number): StatCard => ({ key, icon: Monitor, tone: 'red', label: key, hint: `${key}!`, value })
  const cards = mount(StatCards, { props: { cards: [card('a', 0), card('b')] }, global })
  const values = () => cards.findAll('.cxh-stat-value').map((value) => value.text())
  expect(values()).toEqual(['0', '—'])
  expect(cards.get('[data-testid="stat-a"]').classes()).toContain('is-red')
  await cards.setProps({ loading: true })
  expect(values()).toEqual(['—', '—'])
})
