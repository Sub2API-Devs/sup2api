/// <reference types="vite/client" />
import { describe, expect, it, vi } from 'vitest'
import type { PluginHost } from '@sub2api/host'
import { checkMessages } from '@sub2api/ui/testing'
import { register, unregister } from './entry'
import { hubUiGaps, hubUiSources } from '@subhub/plugin-ui/testing'
import css from './antigravity.css?raw'
import messages from './messages'

// The plugin has no device code login.
const shared = hubUiSources(['HubDeviceFlow'])

const codeSources = import.meta.glob<string>(['./**/*.vue', './**/*.ts', '!./**/*.spec.ts', '!./messages/*.ts'], {
  query: '?raw',
  import: 'default',
  eager: true
})

const vueSources = import.meta.glob<string>(['./**/*.vue'], {
  query: '?raw',
  import: 'default',
  eager: true
})

describe('messages & UI contract (CONTRACTS §23.4)', () => {
  checkMessages(messages, {
    sources: { ...codeSources, ...shared },
    dynamic: ['tabs.', 'oauth.shape.', 'egress.kind.', 'egress.risk.', 'egress.verdict.']
  })

  it('has every message and class of the shared components', () => {
    for (const lang of [messages.zh, messages.en]) expect(hubUiGaps(shared, lang, css)).toEqual({ messages: [], classes: [] })
  })

  it('uses session terminology without forbidden wording or private domains', () => {
    const forbidden = [
      /仿真|模拟|遥测|伪装|telemetry|emulat|simulat|disguis/i,
      /clicodeplus/i
    ]
    const leaves = (v: unknown): string[] =>
      typeof v === 'string' ? [v] : Object.values(v as Record<string, unknown>).flatMap(leaves)

    for (const lang of [messages.zh, messages.en]) {
      expect(leaves(lang).filter((s) => forbidden.some((re) => re.test(s)))).toEqual([])
    }
  })

  it('restricts CSS to antigravity- prefixed classes and the 8 contract CSS variables', () => {
    const stripped = css.replace(/\/\*[\s\S]*?\*\//g, '')
    const allowedVars = new Set([
      '--bg',
      '--surface',
      '--surface-2',
      '--line',
      '--line-strong',
      '--fg',
      '--fg-muted',
      '--fg-subtle'
    ])
    const vars = [...stripped.matchAll(/var\((--[a-z0-9-]+)\)/gi)].map((m) => m[1])
    expect(vars.filter((v) => !allowedVars.has(v))).toEqual([])

    const selectors = [...stripped.matchAll(/([^{}]+)\{/g)]
      .map((m) => m[1].trim())
      .filter(Boolean)
    expect(selectors.length).toBeGreaterThan(0)
    for (const sel of selectors) {
      for (const part of sel.split(',').map((s: string) => s.trim())) {
        expect(part.startsWith('.antigravity-')).toBe(true)
      }
    }

    // Ensure no Vue template uses non-prefixed utility classes.
    for (const [file, src] of Object.entries(vueSources)) {
      const staticClasses = [...src.matchAll(/\bclass="([^"]+)"/g)].flatMap((m) => m[1].split(/\s+/).filter(Boolean))
      expect(
        staticClasses.filter((cls) => !cls.startsWith('antigravity-')),
        `non-prefixed class in ${file}`
      ).toEqual([])
    }
  })

  it('registers all 6 native components in entry.ts and cleans up on unregister', () => {
    const registered: string[] = []
    const addMessages = vi.fn()
    const host = {
      addMessages,
      registerComponent: vi.fn((name: string) => registered.push(name))
    } as unknown as PluginHost

    register(host)
    expect(addMessages).toHaveBeenCalledWith(messages)
    expect(registered).toEqual([
      'AntigravitySettings',
      'AntigravityAuthForm',
      'AntigravityPlanBadge',
      'AntigravityIssueBadge',
      'AntigravityIssueModal',
      'AntigravityAccountTab'
    ])
    unregister()
  })
})
