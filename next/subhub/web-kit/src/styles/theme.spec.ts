import { describe, expect, it } from 'vitest'
import { listShippedSources, readWebFile } from '../testing/sources'

const COLOR_LITERAL =
  /#(?:[0-9a-f]{3,4}|[0-9a-f]{6}|[0-9a-f]{8})\b|\b(?:rgb|hsl|hwb|oklch|oklab|lab|lch)a?\(|:\s*(?:white|black|red|green|blue|gray|grey|orange|yellow)\b/i

const css = readWebFile('src/styles/hub-theme.css').replace(/\/\*[\s\S]*?\*\//g, '')

function readTokens(selector: string): Map<string, string> {
  const start = css.indexOf(`${selector} {`)
  const block = css.slice(start, css.indexOf('}', start))
  return new Map([...block.matchAll(/(--cxh-[\w-]+):\s*([^;]+);/g)].map((m) => [m[1], m[2]]))
}

const light = readTokens(':root')
const dark = new Map([...light, ...readTokens('html.dark')])

type Rgb = [number, number, number]

function hexToRgb(hex: string): Rgb {
  const n = Number.parseInt(hex.slice(1), 16)
  return [(n >> 16) & 255, (n >> 8) & 255, n & 255]
}

function luminance(rgb: Rgb): number {
  const [r, g, b] = rgb.map((v) => {
    const c = v / 255
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

function contrast(a: Rgb, b: Rgb): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x)
  return (hi + 0.05) / (lo + 0.05)
}

const mix = (a: Rgb, b: Rgb, share: number): Rgb =>
  a.map((v, i) => v * share + b[i] * (1 - share)) as Rgb

const SURFACES = ['bg', 'surface', 'surface-soft', 'surface-muted', 'surface-overlay', 'code-bg']
const TEXT_PAIRS: [string, string[]][] = [
  ['text', SURFACES],
  ['text-secondary', SURFACES],
  ['muted', SURFACES],
  ['accent-text', [...SURFACES, 'info-bg']],
  ['success-text', [...SURFACES, 'success-bg']],
  ['warn-text', SURFACES],
  ['danger-text', [...SURFACES, 'danger-bg']],
  ['info-text', ['info-bg', 'surface']],
  ['success-strong', ['success-bg']],
  ['stat-slate-fg', ['stat-slate-bg', 'surface']],
  ['stat-green-fg', ['stat-green-bg', 'surface']],
  ['stat-blue-fg', ['stat-blue-bg', 'surface']],
  ['stat-amber-fg', ['stat-amber-bg', 'surface']],
  ['sidebar-text', ['sidebar-bg', 'sidebar-hover']],
  ['sidebar-muted', ['sidebar-bg']],
  ['on-accent', ['accent', 'accent-glow']],
  ['on-solid', ['primary', 'success', 'warning', 'danger', 'neutral']]
]
const TAG_COLORS = ['primary', 'success', 'warning', 'danger', 'neutral']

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

  it('uses colour literals in hub-theme.css only to define variables', () => {
    const withoutDefinitions = css.replace(/--[\w-]+:[^;]+;/g, '')
    expect(COLOR_LITERAL.test(withoutDefinitions)).toBe(false)
  })

  it('defines every referenced token', () => {
    const used = [css, ...listShippedSources().map((file) => file.code)].flatMap((code) =>
      [...code.matchAll(/var\((--cxh-[\w-]+)/g)].map((m) => m[1])
    )
    expect(used.filter((name) => !light.has(name))).toEqual([])
  })

  it.each([
    ['light', light],
    ['dark', dark]
  ])('keeps %s text at 4.5:1 or better', (_name, tokens) => {
    const resolve = (value = ''): string => {
      const ref = /^var\((--cxh-[\w-]+)\)$/.exec(value)
      return ref ? resolve(tokens.get(ref[1])) : value
    }
    const color = (name: string) => hexToRgb(resolve(tokens.get(`--cxh-${name}`)))
    const failures = TEXT_PAIRS.flatMap(([fg, backgrounds]) =>
      backgrounds
        .map((bg) => ({ pair: `${fg} on ${bg}`, ratio: contrast(color(fg), color(bg)) }))
        .filter(({ ratio }) => !(ratio >= 4.5))
    )
    // Tags and plain buttons put the solid colour on its own 10% tint.
    const tagFailures = TAG_COLORS.map((name) => ({
      pair: `${name} tag`,
      ratio: contrast(color(name), mix(color(name), color('surface'), 0.1))
    })).filter(({ ratio }) => !(ratio >= 4.5))
    expect([...failures, ...tagFailures]).toEqual([])
  })

  it('applies the stored theme without fading the page background', () => {
    const pageRule = /html,\s*body,\s*#app \{([^}]*)\}/.exec(css)?.[1] ?? ''
    expect(pageRule).toContain('background-color')
    expect(pageRule).not.toContain('transition')
  })
})
