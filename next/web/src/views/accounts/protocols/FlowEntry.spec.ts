import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { STooltip } from '@sub2api/ui'
import { i18n } from '@/i18n'
import FlowEntry from './FlowEntry.vue'
import { codex, ep, type } from './fixtures'
import { protocolColumns, type ProtocolColumn } from './protocolBinding'

// The platform list falls back to the built-in catalog.
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { get: vi.fn().mockRejectedValue(new Error('offline')) } }))
enableAutoUnmount(afterEach)

const render = (column: ProtocolColumn, on = false, disabled = false, passthrough = false) => mount(FlowEntry, { props: { column, on, disabled, passthrough }, global: { plugins: [i18n] } })
const codexCols = protocolColumns(codex)

describe('an entry of the protocol flow', () => {
  beforeEach(() => {
    i18n.global.locale.value = 'zh'
  })

  it('names an exit passed through, without a checkbox, a grade or badges', () => {
    const w = render(codexCols.own[0], true, false, true)
    expect(w.attributes('data-protocol')).toBe('openai.responses')
    expect(w.text()).toBe('Responses透传')
    expect(w.find('input').exists()).toBe(false)
    expect(w.find('[data-testid="conversion-grade"]').exists()).toBe(false)
  })

  it('cuts a long name short in its own label, the checkbox inside it', () => {
    const w = render(codexCols.cross[0])
    const label = w.get('label')
    expect(label.find('input[type="checkbox"]').exists()).toBe(true)
    expect(label.get('span').classes()).toContain('truncate')
  })

  it('gives a conversion its grade and the plugin\'s suggestion, the third party and what it loses', () => {
    const [chat] = codexCols.cross
    const w = render(chat)
    expect(w.get('[data-testid="conversion-grade"]').text()).toBe('良好')
    expect(w.text()).toContain('插件建议')
    expect(w.text()).not.toContain('第三方')
    const lossy = { ...chat, conversion: { ...chat.conversion!, lossy_hints: ['no logprobs', 'no n'], inbound: { provider: 'acme', version: '1', third_party: true } } }
    const third = render(lossy)
    expect(third.text()).toContain('第三方')
    expect(third.getComponent(STooltip).props('content')).toBe('no logprobs\nno n')
    expect(w.getComponent(STooltip).props('content')).toBeUndefined()
  })

  it('says what a merged node covers', () => {
    const images = protocolColumns(type(['openai'], [ep('openai.responses', true), ep('openai.images', false, 'good', ['openai.responses']), ep('openai.images_edit', false, 'good', ['openai.responses'])])).cross[0]
    expect(images.ids).toEqual(['openai.images', 'openai.images_edit'])
    expect(render(images).text()).toContain('生成 + 编辑')
  })

  it('emits the tick, not while disabled', async () => {
    const w = render(codexCols.cross[1])
    await w.get('input').setValue(true)
    expect(w.emitted('tick')).toEqual([[true]])
    expect(render(codexCols.cross[1], true, true).get('input').attributes('disabled')).toBeDefined()
  })
})
