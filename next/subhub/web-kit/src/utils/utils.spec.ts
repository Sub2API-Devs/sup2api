import { afterEach, describe, expect, it, vi } from 'vitest'
import { safeExternalUrl } from './externalUrl'
import { formatCountdown, formatSecondsClock } from './format'
import { asList, asRecord, nullableNum, num, optionalNum, str, timestamp } from './parse'
import { runPool } from './pool'

afterEach(() => vi.useRealTimers())

describe('parse', () => {
  it('reads what has the expected type and falls back otherwise', () => {
    expect([asRecord(null), asRecord('x'), asRecord({ a: 1 })]).toEqual([{}, {}, { a: 1 }])
    expect([asList(null), asList({}), asList([1])]).toEqual([[], [], [1]])
    expect([str(1), str(null, 'x'), str('a')]).toEqual(['', 'x', 'a'])
  })

  it('never takes a missing number for zero', () => {
    expect([null, undefined, '', ' ', 'x', Number.NaN, true, 0, '12.5'].map(nullableNum)).toEqual([null, null, null, null, null, null, null, 0, 12.5])
    expect([num(null), num('7'), num({}, 3), optionalNum(null), optionalNum(2)]).toEqual([0, 7, 3, undefined, 2])
  })

  it('keeps times as written and drops empty ones', () => {
    expect([' 2026-01-01 ', '', 1_800_000_000, 0, null].map(timestamp)).toEqual(['2026-01-01', null, 1_800_000_000, null, null])
  })
})

describe('format', () => {
  it('counts down to a moment', () => {
    vi.useFakeTimers({ now: Date.parse('2026-12-29T00:00:00Z') })
    const texts = ['2026-12-31T05:30:00Z', '2026-12-29T03:05:00Z', '2026-12-29T00:00:20Z', '2026-12-28T00:00:00Z', null].map((at) => formatCountdown(at, 'soon'))
    expect(texts).toEqual(['2d 5h', '3h 5m', '1m', 'soon', ''])
  })

  it('shows seconds as a clock', () => {
    expect([900, 65, -5].map(formatSecondsClock)).toEqual(['15:00', '1:05', '0:00'])
  })
})

describe('safeExternalUrl', () => {
  it.each([
    [' https://example.com/appeal ', 'https://example.com/appeal'],
    ['http://example.com/', ''],
    ['javascript:alert(1)', ''],
    ['data:text/html,x', ''],
    ['//example.com/', ''],
    ['https://user:secret@example.com/', ''],
    ['https://user@example.com/', ''],
    ['', ''],
    [null, '']
  ])('%s opens as "%s"', (raw, expected) => {
    expect(safeExternalUrl(raw)).toBe(expected)
  })
})

describe('runPool', () => {
  it('runs every item without exceeding the limit', async () => {
    let running = 0
    let peak = 0
    const seen: number[] = []
    await runPool([0, 1, 2, 3, 4], 2, async (item) => {
      peak = Math.max(peak, ++running)
      await Promise.resolve()
      seen.push(item)
      running -= 1
    })
    expect(seen.sort()).toEqual([0, 1, 2, 3, 4])
    expect(peak).toBe(2)
  })
})
