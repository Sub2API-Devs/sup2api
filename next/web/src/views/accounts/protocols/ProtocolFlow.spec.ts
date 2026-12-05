import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { h } from 'vue'
import { enableAutoUnmount, type VueWrapper } from '@vue/test-utils'
import type { AccountType } from '@/api/types'
import { i18n } from '@/i18n'
import { codex, mountEditor, openai, type Saved } from './fixtures'
import ProtocolFlow from './ProtocolFlow.vue'
import { useProtocolScope, type ProtocolScope } from './useProtocolScope'

// The platform list falls back to the built-in catalog.
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { get: vi.fn().mockRejectedValue(new Error('offline')) } }))
enableAutoUnmount(afterEach)

const MODELS = ['gpt-a', 'gpt-b']

/** A flow per exit of the type over one card state, as the protocol card draws them. */
function render(accountType: AccountType, saved: Saved = { protocols: null, extra_protocols: [] }) {
  let scope: ProtocolScope | undefined
  return mountEditor(editor => {
    scope ??= useProtocolScope(editor, () => MODELS)
    return h('div', editor.columns.value.own.map(exit => h(ProtocolFlow, { exit, scope: scope!, models: MODELS })))
  }, { accountType, saved })
}
const flow = (w: VueWrapper, exit: string) => w.get(`[data-testid="protocol-flow"][data-exit="${exit}"]`)
/** The entry's checkbox on the wide layout (the first of the two drawn). */
const entry = (w: VueWrapper, exit: string, protocol: string) => flow(w, exit).get(`[data-protocol="${protocol}"] input`)
/** The ticked entries of a flow, on the wide layout. */
const ticked = (w: VueWrapper, exit: string) => flow(w, exit).get('ul').findAll('[data-protocol]').filter(e => (e.get('input').element as HTMLInputElement).checked).map(e => e.attributes('data-protocol'))
async function openModels(w: VueWrapper, exit: string) {
  await flow(w, exit).get('[data-testid="protocol-models"]').trigger('click')
  return flow(w, exit).get('[data-testid="protocol-models-panel"]')
}

describe('the protocol flow of an exit', () => {
  beforeEach(() => {
    i18n.global.locale.value = 'zh'
  })

  it('lists the exit passed through, then what converts into it through the common protocol', () => {
    const { w } = render(codex, null)
    const f = flow(w, 'openai.responses')
    expect(f.get('ul').findAll('[data-protocol]').map(e => e.attributes('data-protocol'))).toEqual(['openai.responses', 'openai.chat', 'anthropic.messages'])
    expect(f.find('[data-testid="protocol-hub"]').exists()).toBe(true)
    // A new account opens what the plugin suggests.
    expect(ticked(w, 'openai.responses')).toEqual(['openai.responses', 'openai.chat'])
    expect(f.get('[data-testid="protocol-models"]').text()).toBe('所有模型 ▾')
    // An exit nothing converts into has no common protocol.
    expect(flow(render(openai).w, 'openai.responses').find('[data-testid="protocol-hub"]').exists()).toBe(false)
  })

  it('ticks an entry into extra_protocols and unticks it', async () => {
    const { w, editor } = render(codex)
    await entry(w, 'openai.responses', 'anthropic.messages').setValue(true)
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: ['anthropic.messages'], model_protocols: [] })
    await entry(w, 'openai.responses', 'anthropic.messages').setValue(false)
    expect(editor.binding().extra_protocols).toEqual([])
  })

  it('unticking an exit closes it and what converts into it, whose ticks are greyed', async () => {
    const { w, editor } = render(openai, { protocols: null, extra_protocols: ['anthropic.messages'] })
    await entry(w, 'openai.chat', 'openai.chat').setValue(false)
    expect(editor.binding()).toEqual({ protocols: ['openai.responses', 'openai.responses_ws', 'openai.embeddings'], extra_protocols: [], model_protocols: [] })
    expect(entry(w, 'openai.chat', 'anthropic.messages').attributes('disabled')).toBeDefined()
    expect(flow(w, 'openai.chat').find('[data-testid="protocol-models"]').exists()).toBe(false)
    await entry(w, 'openai.chat', 'openai.chat').setValue(true)
    expect(editor.binding().protocols).toBeNull()
  })

  it('limits an exit to chosen models, the entries ticked into it following', async () => {
    const { w, editor } = render(openai, { protocols: null, extra_protocols: ['anthropic.messages'] })
    const panel = await openModels(w, 'openai.chat')
    await panel.findAll('input[type="radio"]')[1].setValue()
    await panel.findAll('button').find(b => b.text() === 'gpt-b')!.trigger('click')
    expect(flow(w, 'openai.chat').get('[data-testid="protocol-models"]').text()).toBe('1 个模型 ▾')
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: [], model_protocols: [
      { models: ['gpt-a'], protocols: ['openai.chat', 'openai.responses', 'openai.responses_ws', 'openai.embeddings', 'anthropic.messages'] },
      { models: ['*'], protocols: ['openai.responses', 'openai.responses_ws', 'openai.embeddings'] }
    ] })
    // An entry ticked now serves the exit's models.
    await entry(w, 'openai.chat', 'gemini.generate').setValue(true)
    expect(editor.binding().model_protocols[0].protocols).toEqual(expect.arrayContaining(['gemini.generate', 'gemini.stream_generate']))
    expect(editor.binding().extra_protocols).toEqual([])
  })

  it('does not limit the only exit to chosen models', async () => {
    const { w, editor } = render(codex)
    const panel = await openModels(w, 'openai.responses')
    expect(panel.findAll('input[type="radio"]')[1].attributes('disabled')).toBeDefined()
    expect(panel.find('[data-testid="protocol-only-exit"]').exists()).toBe(true)
    expect(editor.binding().model_protocols).toEqual([])
    // Another exit open: it may be limited.
    const many = render(openai)
    expect((await openModels(many.w, 'openai.chat')).find('[data-testid="protocol-only-exit"]').exists()).toBe(false)
  })
})
