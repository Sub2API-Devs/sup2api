import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { i18n } from '@/i18n'
import KeyActivityCell from './KeyActivityCell.vue'
import { apiKey } from './testing/cells'

const NOW = new Date(2026, 11, 30, 12)
const DAY = 86400_000
const at = (days: number) => new Date(NOW.getTime() + days * DAY).toISOString()

describe('API key activity cell', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(NOW)
    i18n.global.locale.value = 'zh'
  })
  afterEach(() => vi.useRealTimers())
  const expiry = (expires_at: string | null) => {
    const line = mount(KeyActivityCell, { props: { apiKey: apiKey({ expires_at }) }, global: { plugins: [i18n] } }).get('[data-expiry]')
    return { state: line.attributes('data-expiry'), text: line.text().replace(/\s+/g, ''), classes: line.classes().join(' '), title: line.element.querySelector('time')?.title }
  }

  it('says when the key was last used', () => {
    const w = mount(KeyActivityCell, { props: { apiKey: apiKey({ last_used_at: null }) }, global: { plugins: [i18n] } })
    expect(w.text()).toContain('从未')
    const used = (last_used_at: string) => mount(KeyActivityCell, { props: { apiKey: apiKey({ last_used_at }) }, global: { plugins: [i18n] } }).get('time')
    expect(used(at(-1)).text()).toBe('1天前')
    expect(used(at(-10)).text()).toBe('2026-12-20')
    expect(used(at(-10)).attributes('title')).toBe('2026-12-20 12:00:00')
  })

  it('words the expiry by how near it is, the exact time in the title', () => {
    expect(expiry(null)).toMatchObject({ state: 'never', text: '永不过期', classes: 'text-fg-subtle' })
    expect(expiry(at(92))).toMatchObject({ state: 'later', text: '2027-04-01到期', classes: 'text-fg-muted', title: '2027-04-01 12:00:00' })
    expect(expiry(at(3))).toMatchObject({ state: 'soon', text: '3天后到期', classes: expect.stringContaining('text-warning-700') })
    expect(expiry(at(-10))).toMatchObject({ state: 'expired', text: '2026-12-20过期', classes: expect.stringContaining('text-red-600') })
  })
})
