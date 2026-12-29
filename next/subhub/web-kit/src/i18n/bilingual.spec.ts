import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { expect, it } from 'vitest'

// The behaviour is covered by createPreferences.spec.ts.
it('splits messages with the same code as the plugin UIs', () => {
  const code = (path: string) => {
    const s = readFileSync(resolve(process.cwd(), path), 'utf8')
    return s.slice(s.indexOf('export type BilingualSide'))
  }
  expect(code('src/i18n/bilingual.ts')).toBe(code('../plugin-ui/src/bilingual.ts'))
})
