/// <reference types="vite/client" />
import { describe, expect, it } from 'vitest'
import { checkMessages } from '@sub2api/ui/testing'
import messages from './messages'

const texts = (o: unknown): string[] => (o && typeof o === 'object' ? Object.values(o).flatMap(texts) : [String(o)])

describe('messages', () => {
  checkMessages(messages, {
    sources: import.meta.glob<string>(['./*.vue', './*.ts', '!./*.spec.ts', '!./messages*.ts'], { query: '?raw', import: 'default', eager: true }),
    // Keys looked up with a computed suffix: t(`tabs.${…}`), t(`state.${…}`), t(`mode.${…}`), t(`cfg.rounds.${…}`), t(`cfg.schedule.${…}`), t(`acct.sources.${…}`), t(`history.vote.${…}`), t(`history.analysis.${…}`).
    dynamic: ['tabs.', 'state.', 'mode.', 'cfg.rounds.', 'cfg.schedule.', 'acct.sources.', 'history.vote.', 'history.analysis.']
  })

  it('keeps the wording neutral', () => {
    const all = [...texts(messages.zh), ...texts(messages.en)]
    expect(all.filter((s) => s.includes('降智'))).toEqual([])
  })
})
