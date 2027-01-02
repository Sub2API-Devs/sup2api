/// <reference types="vite/client" />
import { expect, it } from 'vitest'
import { isTimezone } from './settings'
import { IANA_TIMEZONES } from './timezones'

// The plugin and the image of Codex Hub are built apart, and @subhub/plugin-ui is also part of plugins without time zones.
it('offers the same time zones as the console of Codex Hub', () => {
  const code = import.meta.glob<string>(['./timezones.ts', '../../../../../hubs/codex/web/src/utils/timezones.ts'], {
    query: '?raw',
    import: 'default',
    eager: true
  })
  const [hub, own] = Object.values(code)
  expect(Object.keys(code)).toHaveLength(2)
  expect(own).toBe(hub)
})

it('takes the names Codex Hub takes', () => {
  expect(IANA_TIMEZONES.filter((name) => !isTimezone(name))).toEqual([])
  expect(isTimezone('UTC')).toBe(true)
  for (const name of ['', 'server', 'proxy', 'EST', 'Mars/Base', undefined, null, 8]) expect(isTimezone(name)).toBe(false)
})
