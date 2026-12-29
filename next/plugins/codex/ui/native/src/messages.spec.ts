/// <reference types="vite/client" />
import { describe, expect, it } from 'vitest'
import { checkMessages } from '@sub2api/ui/testing'
import messages from './messages'
import { hubUiGaps, hubUiSources } from '@subhub/plugin-ui/testing'
import css from './codex.css?raw'
import { USAGE_POLICY_LINKS } from './links'
import { KNOWN_PLANS } from './plans'

const shared = hubUiSources(['useAccountIssue'])

describe('messages', () => {
  checkMessages(messages, {
    sources: {
      ...import.meta.glob<string>(['./*.vue', './*.ts', '!./*.spec.ts'], { query: '?raw', import: 'default', eager: true }),
      ...shared
    },
    // Keys looked up with a computed suffix: the console's plugin.codex.tabs.<component>, t(`plan.${p}`), t(`notice.links.${key}`), t(`oauth.shape.${s}`), t(`reset.window${key}`).
    dynamic: ['tabs.', 'plan.', 'notice.links.', 'oauth.shape.', 'reset.window']
  })

  it('has every message and class of the shared components', () => {
    for (const lang of [messages.zh, messages.en]) expect(hubUiGaps(shared, lang, css)).toEqual({ messages: [], classes: [] })
  })

  it('describes client behaviour in terms of sessions, not internals', () => {
    const internals = [
      /仿真|模拟|遥测|伪装|官方客户端|telemetry|emulat|simulat|disguis|official (codex )?client/i,
      /多节点|跨节点|multi-node|across nodes|UUIDv7/i,
      // Field names; cxh_ak_ and cxh_adm_ are the prefixes of keys users paste.
      /(?<!\w)(?!cxh_)[a-z]+_[a-z]\w*|turn-metadata/
    ]
    const texts = (v: unknown): string[] => (typeof v === 'string' ? [v] : Object.values(v as object).flatMap(texts))
    for (const lang of [messages.zh, messages.en]) expect(texts(lang).filter((s) => internals.some((r) => r.test(s)))).toEqual([])
  })

  it('names every known plan', () => {
    for (const lang of [messages.zh, messages.en]) expect(KNOWN_PLANS.filter((p) => !(p in lang.plan))).toEqual([])
  })

  it('names every policy link', () => {
    for (const lang of [messages.zh, messages.en]) expect(USAGE_POLICY_LINKS.filter((l) => !(l.key in lang.notice.links))).toEqual([])
  })
})
