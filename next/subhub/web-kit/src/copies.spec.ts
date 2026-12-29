import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { expect, it } from 'vitest'

// The image of a Hub has this package only, that of the plugins plugin-ui only: neither can import from the other.
it.each([
  ['src/i18n/bilingual.ts', '../plugin-ui/src/bilingual.ts'],
  ['src/utils/externalUrl.ts', '../plugin-ui/src/externalUrl.ts'],
  ['src/utils/agentId.ts', '../plugin-ui/src/agentId.ts']
])('%s is the same as in the plugin UIs', (mine, theirs) => {
  const code = (path: string) => readFileSync(resolve(process.cwd(), path), 'utf8')
  expect(code(mine)).toBe(code(theirs))
})
