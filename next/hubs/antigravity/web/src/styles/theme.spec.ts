import { describe, expect, it } from 'vitest'
import { listShippedSources, readWebFile } from '@/testing/sources'

const COLOR_LITERAL =
  /#(?:[0-9a-f]{3,4}|[0-9a-f]{6}|[0-9a-f]{8})\b|\b(?:rgb|hsl|hwb|oklch|oklab|lab|lch)a?\(|:\s*(?:white|black|red|green|blue|gray|grey|orange|yellow)\b/i

// The tokens themselves, light and dark, are checked in web-kit.
const themeCss = readWebFile('../../../subhub/web-kit/src/styles/hub-theme.css')

describe('theme tokens', () => {
  it('keeps colour literals out of components and scripts', () => {
    const offenders = listShippedSources().flatMap((file) =>
      file.code
        .split('\n')
        .filter((line) => COLOR_LITERAL.test(line))
        .map((line) => `${file.path}: ${line.trim()}`)
    )
    expect(offenders).toEqual([])
  })

  it('uses only tokens the shared theme defines', () => {
    const defined = new Set([...themeCss.matchAll(/(--cxh-[\w-]+):/g)].map((m) => m[1]))
    const used = listShippedSources().flatMap((file) => [...file.code.matchAll(/var\((--cxh-[\w-]+)/g)].map((m) => m[1]))
    expect(used.length).toBeGreaterThan(0)
    expect(used.filter((name) => !defined.has(name))).toEqual([])
  })
})
