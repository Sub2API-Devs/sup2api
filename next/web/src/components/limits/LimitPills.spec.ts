import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import LimitPills from './LimitPills.vue'
import { figureTone, formatLimitFigure, usedShare, type LimitFigure } from './limitFigures'

const figure = (used: number | undefined, limit: number, key: LimitFigure['key'] = 'rpm'): LimitFigure => ({ key, used, limit })
const render = (figures: LimitFigure[], muted = false) => mount(LimitPills, { props: { figures, muted } })
const pill = (w: ReturnType<typeof render>, key = 'rpm') => w.get(`[data-limit="${key}"]`)
const fill = (w: ReturnType<typeof render>) => pill(w).find('[aria-hidden="true"]')

describe('limit figures', () => {
  it('reads used/cap, only the use without a cap, and — for a use that was not reported', () => {
    expect([figure(51, 60), figure(1234, 0), figure(0, 0), figure(undefined, 0), figure(undefined, 200_000)].map(formatLimitFigure)).toEqual([
      '51/60', '1.2K', '0', '—', '—/200K'
    ])
  })
  it('has no tone and no share without a cap or a reported use', () => {
    for (const f of [figure(9, 0), figure(undefined, 60), figure(undefined, 0)]) expect([figureTone(f), usedShare(f)]).toEqual(['none', 0])
    expect([79, 80, 99, 100, 130].map(n => figureTone(figure(n, 100)))).toEqual(['ok', 'warning', 'warning', 'danger', 'danger'])
    expect(usedShare(figure(130, 100))).toBe(1)
  })
})

describe('limit pills', () => {
  it('draws the figures in the order given, each in its own hue, the share as the fill', () => {
    const w = render([figure(1, 4, 'concurrency'), figure(15, 60), figure(900, 0, 'tpm')])
    expect(w.findAll('[data-limit]').map(p => [p.attributes('data-limit'), p.text()])).toEqual([['concurrency', '1/4'], ['rpm', '15/60'], ['tpm', '900']])
    expect(pill(w).classes()).toEqual(expect.arrayContaining(['bg-rose-50', 'text-rose-700']))
    expect(fill(w).attributes('style')).toContain('25%')
    expect(pill(w, 'tpm').find('[aria-hidden="true"]').exists()).toBe(false)
  })
  it('rings a pill in amber from 80 % and in red at the cap', () => {
    expect(pill(render([figure(48, 60)])).classes()).toEqual(expect.arrayContaining(['bg-rose-50', 'text-warning-700', 'ring-warning-500/60']))
    const full = render([figure(60, 60)])
    expect(pill(full).classes()).toEqual(expect.arrayContaining(['text-danger-700', 'ring-danger-500/60']))
    expect(fill(full).classes()).toContain('bg-danger-500/30')
  })
  it('fades an idle or unreported figure only without a cap', () => {
    for (const f of [figure(0, 0), figure(undefined, 0)]) expect(pill(render([f])).classes()).toContain('opacity-60')
    for (const f of [figure(3, 0), figure(0, 60), figure(undefined, 60)]) expect(pill(render([f])).classes()).not.toContain('opacity-60')
  })
  it('muted: fades the row and raises no alarm', () => {
    const w = render([figure(60, 60)], true)
    expect(w.classes()).toContain('opacity-50')
    expect(pill(w).classes()).toContain('text-rose-700')
    expect(w.html()).not.toMatch(/danger|warning|ring-1/)
    expect(render([figure(60, 60)]).classes()).not.toContain('opacity-50')
  })
  it('adds what #after renders to the text of a figure', () => {
    const w = mount(LimitPills, { props: { figures: [figure(3, 20, 'sessions'), figure(1, 0)] }, slots: { after: '<template #after="{ figure }">·{{ figure.key }}</template>' } })
    expect(w.findAll('[data-limit]').map(p => p.text())).toEqual(['3/20·sessions', '1·rpm'])
  })
})
