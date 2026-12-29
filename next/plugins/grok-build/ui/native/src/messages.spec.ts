/// <reference types="vite/client" />
import { describe, expect, it } from 'vitest'
import { checkMessages } from '@sub2api/ui/testing'
import messages from './messages'

const sources = import.meta.glob<string>(['./*.vue', './*.ts', '!./*.spec.ts', '!./messages.ts'], {
  query: '?raw',
  import: 'default',
  eager: true,
})

describe('messages', () => {
  // tabs.<component> is looked up by the console.
  checkMessages(messages, { sources, dynamic: ['tabs.'] })

  it('describe what the plugin does in plain words', () => {
    const banned = /遥测|伪装|仿真|模拟|telemetry|disguise|impersonat|spoof|simulat|emulat/i
    const texts = (v: unknown): string[] => (typeof v === 'string' ? [v] : Object.values(v as object).flatMap(texts))
    expect(texts(messages).filter((s) => banned.test(s))).toEqual([])
  })
})
