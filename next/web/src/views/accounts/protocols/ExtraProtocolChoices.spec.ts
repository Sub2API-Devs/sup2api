import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { i18n } from '@/i18n'
import ExtraProtocolChoices from './ExtraProtocolChoices.vue'
import { selectable } from './fixtures'

// The platform list falls back to the built-in catalog.
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { get: vi.fn().mockRejectedValue(new Error('offline')) } }))
enableAutoUnmount(afterEach)

const render = (options: ReturnType<typeof selectable>[], stale: string[] = []) => mount(ExtraProtocolChoices, { props: { options, stale, modelValue: [] }, global: { plugins: [i18n] } })

describe('extra protocols to tick in a bulk edit', () => {
  beforeEach(() => {
    i18n.global.locale.value = 'zh'
  })

  it('titles the domains when the options carry more than one, stale ones last', () => {
    const w = render(
      [
        selectable('openai.embeddings', 'gemini.batch_embed', 'fair', { domain: 'embeddings' }),
        selectable('openai.chat', 'gemini.generate', 'fair', { domain: 'chat' }),
        selectable('openai.images', 'gemini.generate', 'fair', { domain: 'images' })
      ],
      ['acme.chat']
    )
    expect(w.findAll('li').map(li => li.attributes('data-domain') ?? li.attributes('data-protocol'))).toEqual(['chat', 'openai.chat', 'images', 'openai.images', 'embeddings', 'openai.embeddings', 'acme.chat'])
    expect(w.findAll('[data-testid="extra-choices-domain"]').map(h => h.text())).toEqual(['对话', '生图', '嵌入'])
  })

  it('lists them plainly when they carry one', () => {
    const w = render([selectable('openai.chat', 'openai.responses'), selectable('anthropic.messages', 'openai.responses')])
    expect(w.find('[data-testid="extra-choices-domain"]').exists()).toBe(false)
    expect(w.findAll('li[data-protocol]').map(li => li.attributes('data-protocol'))).toEqual(['openai.chat', 'anthropic.messages'])
  })

  it('ticks and unticks', async () => {
    const w = render([selectable('openai.chat', 'openai.responses', 'fair', { domain: 'chat' })])
    await w.get('li[data-protocol="openai.chat"] input').setValue(true)
    expect(w.emitted('update:modelValue')?.[0]).toEqual([['openai.chat']])
  })
})
