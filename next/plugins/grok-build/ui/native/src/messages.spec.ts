/// <reference types="vite/client" />
import { describe, expect, it } from 'vitest'
import { checkMessages } from '@sub2api/ui/testing'
import { hubUiGaps, hubUiSources } from '@subhub/plugin-ui/testing'
import css from './grok-build.css?raw'
import messages from './messages'

const shared = hubUiSources(['useAccountIssue'])

const sources = import.meta.glob<string>(['./*.vue', './*.ts', '!./*.spec.ts'], {
  query: '?raw',
  import: 'default',
  eager: true,
})

describe('messages', () => {
  // tabs.<component> is looked up by the console.
  checkMessages(messages, { sources: { ...sources, ...shared }, dynamic: ['tabs.', 'oauth.shape.'] })

  it('has every message and class of the shared components', () => {
    for (const lang of [messages.zh, messages.en]) expect(hubUiGaps(shared, lang, css)).toEqual({ messages: [], classes: [] })
  })

  it('describe what the plugin does in plain words', () => {
    const banned = /遥测|伪装|仿真|模拟|telemetry|disguise|impersonat|spoof|simulat|emulat/i
    const texts = (v: unknown): string[] => (typeof v === 'string' ? [v] : Object.values(v as object).flatMap(texts))
    expect(texts(messages).filter((s) => banned.test(s))).toEqual([])
  })
})
