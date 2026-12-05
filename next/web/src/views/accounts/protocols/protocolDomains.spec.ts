import { describe, expect, it } from 'vitest'
import { byDomain, domainRank } from './protocolDomains'

describe('protocol domains', () => {
  it('ranks the known domains, then the unknown', () => {
    expect(['other', 'images', 'chat', 'count_tokens', 'embeddings'].sort((a, b) => domainRank(a) - domainRank(b))).toEqual(['chat', 'images', 'embeddings', 'count_tokens', 'other'])
    expect(domainRank(undefined)).toBe(domainRank('other'))
    expect(domainRank('video')).toBeGreaterThan(domainRank('other'))
  })

  it('groups in domain order and keeps the order within a group', () => {
    const items = [
      { id: 'openai.embeddings', domain: 'embeddings' },
      { id: 'openai.chat', domain: 'chat' },
      { id: 'acme.video', domain: undefined },
      { id: 'openai.images', domain: 'images' },
      { id: 'gemini.embed', domain: 'embeddings' },
      { id: 'anthropic.messages', domain: 'chat' }
    ]
    expect(byDomain(items, i => i.domain).map(g => [g.domain, g.items.map(i => i.id)])).toEqual([
      ['chat', ['openai.chat', 'anthropic.messages']],
      ['images', ['openai.images']],
      ['embeddings', ['openai.embeddings', 'gemini.embed']],
      ['other', ['acme.video']]
    ])
    expect(byDomain([], () => 'chat')).toEqual([])
  })
})
