/// <reference types="vite/client" />
import { describe, expect, it } from 'vitest'

// The image of a Hub has web-kit only, that of the plugins this package only: neither can import from the other.
const here = import.meta.glob<string>(['./bilingual.ts', './externalUrl.ts', './agentId.ts'], { query: '?raw', import: 'default', eager: true })
const there = import.meta.glob<string>(
  ['../../web-kit/src/i18n/bilingual.ts', '../../web-kit/src/utils/externalUrl.ts', '../../web-kit/src/utils/agentId.ts'],
  { query: '?raw', import: 'default', eager: true }
)

describe('the code shared with the Hub consoles', () => {
  it.each([
    ['./bilingual.ts', '../../web-kit/src/i18n/bilingual.ts'],
    ['./externalUrl.ts', '../../web-kit/src/utils/externalUrl.ts'],
    ['./agentId.ts', '../../web-kit/src/utils/agentId.ts']
  ])('%s is the same in both packages', (mine, theirs) => {
    expect(here[mine]).toBeTruthy()
    expect(here[mine]).toBe(there[theirs])
  })
})
