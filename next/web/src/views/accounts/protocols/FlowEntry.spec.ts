import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { h } from 'vue'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { STooltip } from '@sub2api/ui'
import { mountPinned } from '@sub2api/ui/testing'
import { i18n } from '@/i18n'
import FlowEntry from './FlowEntry.vue'
import { codex, images } from './fixtures'
import { protocolColumns, type ProtocolColumn } from './protocolBinding'

// The platform list falls back to the built-in catalog.
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { get: vi.fn().mockRejectedValue(new Error('offline')) } }))
enableAutoUnmount(afterEach)

const render = (column: ProtocolColumn, on = false, disabled = false, passthrough = false) => mount(FlowEntry, { props: { column, on, disabled, passthrough }, global: { plugins: [i18n] }, attachTo: document.body })
const codexCols = protocolColumns(codex)
const endpointList = '2 个端点\nPOST /openai.images\nPOST /openai.images/edits'
const tooltip = () => document.body.querySelector('[role="tooltip"]')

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

  it('says how many endpoints a protocol of several opens on a focusable badge, listing them as its tooltip and name', async () => {
    const w = render(protocolColumns(images).own[0], true, false, true)
    const badge = w.get<HTMLElement>('[data-testid="protocol-endpoints"]')
    expect(badge.text()).toBe('2 个端点')
    expect(badge.attributes()).toMatchObject({ role: 'note', tabindex: '0', 'aria-label': endpointList })
    expect(badge.attributes('title')).toBeUndefined()
    badge.element.focus()
    await w.vm.$nextTick()
    expect(tooltip()?.textContent).toBe(endpointList)
    const lossy = { ...protocolColumns(images).own[0], conversion: { ...codexCols.cross[0].conversion!, lossy_hints: ['no mask'] } }
    expect(render(lossy).getComponent(STooltip).props('content')).toBe(`no mask\n\n${endpointList}`)
    expect(render(codexCols.own[0], true, false, true).find('[data-testid="protocol-endpoints"]').exists()).toBe(false)
  })

  // A browser focuses an element with a tabindex on a tap before its click;
  // happy-dom does not, so the test focuses it as the browser would.
  it('shows the endpoints on a tap of the badge on a touch screen, the click leaving them shown', async () => {
    const w = mountPinned(FlowEntry, { props: { column: protocolColumns(images).own[0], on: true, passthrough: true }, global: { plugins: [i18n] } }, { touch: true })
    const badge = w.get<HTMLElement>('[data-testid="protocol-endpoints"]')
    await badge.trigger('pointerdown')
    badge.element.focus()
    await badge.trigger('click')
    expect(tooltip()?.textContent).toBe(endpointList)
    badge.element.blur()
    await w.vm.$nextTick()
    expect(tooltip()).toBeNull()
  })

  it('emits the tick, not while disabled', async () => {
    const w = render(codexCols.cross[1])
    await w.get('input').setValue(true)
    expect(w.emitted('tick')).toEqual([[true]])
    expect(render(codexCols.cross[1], true, true).get('input').attributes('disabled')).toBeDefined()
  })

  it('puts its slot (the models button) on the right, on a line of its own on a phone', () => {
    const w = mount(FlowEntry, { props: { column: codexCols.cross[0], on: true }, slots: { default: () => h('button', 'All models') }, global: { plugins: [i18n] } })
    const slot = w.get('button').element.parentElement!
    expect(slot.parentElement).toBe(w.element)
    expect(slot.classList).toContain('max-sm:basis-full')
    expect(w.classes()).toEqual(expect.arrayContaining(['flex-wrap', 'sm:flex-nowrap', 'sm:h-9']))
    expect(render(codexCols.cross[0], true).findAll('button')).toHaveLength(0)
  })
})
