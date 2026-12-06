import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { h, nextTick } from 'vue'
import { enableAutoUnmount, type VueWrapper } from '@vue/test-utils'
import type { AccountType } from '@/api/types'
import { i18n } from '@/i18n'
import { codex, codexImages, mountEditor, openai, type Saved } from './fixtures'
import { flowGeometry, type FlowLink } from './flowLayout'
import FlowLinks from './FlowLinks.vue'
import ProtocolFlow from './ProtocolFlow.vue'
import { useProtocolScope, type ProtocolScope } from './useProtocolScope'

// The platform list falls back to the built-in catalog.
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { get: vi.fn().mockRejectedValue(new Error('offline')) } }))
enableAutoUnmount(afterEach)
afterEach(() => vi.restoreAllMocks())

const MODELS = ['gpt-a', 'gpt-b']

/** A flow per exit of the type over one card state, as the protocol card draws them. */
function render(accountType: AccountType, saved: Saved = { protocols: null, extra_protocols: [] }, models = MODELS) {
  let scope: ProtocolScope | undefined
  return mountEditor(editor => {
    scope ??= useProtocolScope(editor, () => models)
    return h('div', editor.columns.value.own.map(exit => h(ProtocolFlow, { exit, scope: scope!, models })))
  }, { accountType, saved, models })
}
const flow = (w: VueWrapper, exit: string) => w.get(`[data-testid="protocol-flow"][data-exit="${exit}"]`)
/** The checkbox of an entry converted into an exit. */
const entry = (w: VueWrapper, exit: string, protocol: string) => flow(w, exit).get(`[data-protocol="${protocol}"] input`)
/** The checkbox of the exit itself. */
const exitBox = (w: VueWrapper, exit: string) => flow(w, exit).get('[data-testid="protocol-exit"] input')
/** The ticked entries of a flow. */
const ticked = (w: VueWrapper, exit: string) => flow(w, exit).findAll('[data-protocol] input').filter(i => (i.element as HTMLInputElement).checked).map(i => i.element.closest('[data-protocol]')!.getAttribute('data-protocol'))
/** The models button of an exit, or of an entry converted into it. */
const modelsButton = (w: VueWrapper, exit: string, protocol?: string) => flow(w, exit).get(`${protocol ? `[data-protocol="${protocol}"]` : '[data-testid="protocol-exit"]'} [data-testid="protocol-models"]`)
/** Opens the models panel of an exit, or of an entry converted into it. */
async function openModels(w: VueWrapper, exit: string, protocol?: string) {
  const button = modelsButton(w, exit, protocol)
  await button.trigger('click')
  return w.get(`[id="${button.attributes('aria-controls')}"]`)
}
/** The models panels shown on the card, by the protocol whose button opened them. */
const openPanels = (w: VueWrapper) => w.findAll('[data-testid="protocol-models"][aria-expanded="true"]').map(b => b.element.closest('[data-protocol], [data-exit]')!.getAttribute('data-protocol') ?? 'exit')
/** Where the link of an entry into the common protocol starts. */
const linkFrom = (w: VueWrapper, exit: string, protocol: string) => flow(w, exit).findAllComponents(FlowLinks)[0].props('links').find((l: FlowLink) => l.key === protocol)!.from

describe('the protocol flow of an exit', () => {
  beforeEach(() => {
    i18n.global.locale.value = 'zh'
  })

  it('lists the exit passed through, then what converts into it through the common protocol', () => {
    const { w } = render(codex, null)
    const f = flow(w, 'openai.responses')
    expect(f.get('[data-testid="protocol-entries"]').findAll('[data-protocol]').map(e => e.attributes('data-protocol'))).toEqual(['openai.responses', 'openai.chat', 'anthropic.messages'])
    expect(f.find('[data-testid="protocol-hub"]').exists()).toBe(true)
    // A link per entry into the common protocol, the one passed through beside it; two out of it into the exit.
    expect(f.findAllComponents(FlowLinks).map((l: VueWrapper) => l.findAll('path').length)).toEqual([3, 2])
    // A new account opens what the plugin suggests.
    expect([(exitBox(w, 'openai.responses').element as HTMLInputElement).checked, ticked(w, 'openai.responses')]).toEqual([true, ['openai.chat']])
    expect(modelsButton(w, 'openai.responses').text()).toBe('所有模型')
    // An exit nothing converts into has no common protocol.
    expect(flow(render(openai).w, 'openai.responses').find('[data-testid="protocol-hub"]').exists()).toBe(false)
  })

  it('ticks the exit on its node only: the entry passed through is only named', () => {
    const { w } = render(codex)
    const direct = flow(w, 'openai.responses').get('[data-protocol="openai.responses"]')
    expect(direct.find('input').exists()).toBe(false)
    expect(direct.text()).toBe('Responses透传')
    expect(flow(w, 'openai.responses').get('[data-testid="protocol-exit"]').text()).toContain('Responses')
  })

  it('says whether the models of the exit are shown, and which panel shows them', async () => {
    const { w } = render(codex)
    const button = modelsButton(w, 'openai.responses')
    expect([button.attributes('aria-expanded'), button.attributes('aria-controls')]).toEqual(['false', undefined])
    expect(button.get('svg').attributes('aria-hidden')).toBe('true')
    const panel = await openModels(w, 'openai.responses')
    expect(button.attributes('aria-expanded')).toBe('true')
    expect(button.attributes('aria-controls')).toBe(panel.attributes('id'))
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
    await exitBox(w, 'openai.chat').setValue(false)
    expect(editor.binding()).toEqual({ protocols: ['openai.responses', 'openai.responses_ws', 'openai.embeddings'], extra_protocols: [], model_protocols: [] })
    expect(entry(w, 'openai.chat', 'anthropic.messages').attributes('disabled')).toBeDefined()
    expect(flow(w, 'openai.chat').find('[data-testid="protocol-exit"] [data-testid="protocol-models"]').exists()).toBe(false)
    await exitBox(w, 'openai.chat').setValue(true)
    expect(editor.binding().protocols).toBeNull()
  })

  it('lets an entry still open into a closed exit (old data) be unticked', async () => {
    const { w, editor } = render(openai, { protocols: ['openai.responses', 'openai.responses_ws', 'openai.embeddings'], extra_protocols: ['anthropic.messages'] })
    expect(entry(w, 'openai.chat', 'anthropic.messages').attributes('disabled')).toBeUndefined()
    await entry(w, 'openai.chat', 'anthropic.messages').setValue(false)
    expect(editor.binding().extra_protocols).toEqual([])
    expect(entry(w, 'openai.chat', 'anthropic.messages').attributes('disabled')).toBeDefined()
  })

  it('limits an exit to chosen models, the entries ticked into it following', async () => {
    const { w, editor } = render(openai, { protocols: null, extra_protocols: ['anthropic.messages'] })
    const panel = await openModels(w, 'openai.chat')
    await panel.findAll('input[type="radio"]')[1].setValue()
    await panel.findAll('button').find(b => b.text() === 'gpt-b')!.trigger('click')
    expect(modelsButton(w, 'openai.chat').text()).toBe('1 个模型')
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: [], model_protocols: [
      { models: ['gpt-a'], protocols: ['openai.chat', 'openai.responses', 'openai.responses_ws', 'openai.embeddings', 'anthropic.messages'] },
      { models: ['*'], protocols: ['openai.responses', 'openai.responses_ws', 'openai.embeddings'] }
    ] })
    // An entry ticked now serves the exit's models.
    await entry(w, 'openai.chat', 'gemini.generate').setValue(true)
    expect(editor.binding().model_protocols[0].protocols).toContain('gemini.generate')
    expect(editor.binding().extra_protocols).toEqual([])
  })

  it('does not limit the only exit to chosen models', async () => {
    const { w, editor } = render(codex)
    const panel = await openModels(w, 'openai.responses')
    expect(panel.findAll('input[type="radio"]')[1].attributes('disabled')).toBeDefined()
    expect(panel.find('[data-testid="protocol-only-exit"]').exists()).toBe(true)
    expect(editor.binding().model_protocols).toEqual([])
    // An exit left the only one open goes back to every model.
    const limited = render(openai, { protocols: ['openai.chat', 'openai.responses'], extra_protocols: [], model_protocols: [{ models: ['gpt-a'], protocols: ['openai.chat', 'openai.responses'] }, { models: ['*'], protocols: ['openai.responses'] }] })
    expect(modelsButton(limited.w, 'openai.chat').text()).toBe('1 个模型')
    await exitBox(limited.w, 'openai.responses').setValue(false)
    expect(modelsButton(limited.w, 'openai.chat').text()).toBe('所有模型')
    expect(limited.editor.binding()).toEqual({ protocols: ['openai.chat'], extra_protocols: [], model_protocols: [] })
    // Another exit open: it may be limited.
    const many = render(openai)
    expect((await openModels(many.w, 'openai.chat')).find('[data-testid="protocol-only-exit"]').exists()).toBe(false)
  })

  it('gives a ticked converted entry a models button, following the exit, its panel opening under it', async () => {
    const { w } = render(codexImages, null)
    const f = flow(w, 'openai.responses')
    // Not on the entry passed through, nor on one not ticked.
    expect(f.find('[data-protocol="openai.responses"] [data-testid="protocol-models"]').exists()).toBe(false)
    expect(f.find('[data-protocol="openai.images"] [data-testid="protocol-models"]').exists()).toBe(false)
    const button = modelsButton(w, 'openai.responses', 'openai.chat')
    expect([button.text(), button.attributes('aria-expanded'), button.attributes('aria-controls')]).toEqual(['所有模型', 'false', undefined])
    const panel = await openModels(w, 'openai.responses', 'openai.chat')
    expect(button.attributes('aria-expanded')).toBe('true')
    expect(panel.element.closest('li')!.querySelector('[data-protocol]')!.getAttribute('data-protocol')).toBe('openai.chat')
    expect(panel.findAll('label').map(l => l.text())).toEqual(['跟随出口', '指定模型'])
    expect((panel.findAll('input[type="radio"]')[0].element as HTMLInputElement).checked).toBe(true)
    // Unticked, its button and panel go.
    await entry(w, 'openai.responses', 'openai.chat').setValue(false)
    expect(f.find('[data-protocol="openai.chat"] [data-testid="protocol-models"]').exists()).toBe(false)
    expect(f.find('[data-testid="protocol-models-panel"]').exists()).toBe(false)
  })

  it('gives OpenAI Images only gpt-image-2 in its panel, the only exit still serving every model', async () => {
    const { w, editor } = render(codexImages, { protocols: null, extra_protocols: ['openai.chat'] }, ['gpt-5.5', 'gpt-image-2'])
    await entry(w, 'openai.responses', 'openai.images').setValue(true)
    const panel = await openModels(w, 'openai.responses', 'openai.images')
    await panel.findAll('input[type="radio"]')[1].setValue()
    expect(modelsButton(w, 'openai.responses', 'openai.images').text()).toBe('2 个模型')
    await panel.findAll('button').find(b => b.text() === 'gpt-5.5')!.trigger('click')
    expect(modelsButton(w, 'openai.responses', 'openai.images').text()).toBe('1 个模型')
    expect([modelsButton(w, 'openai.responses').text(), modelsButton(w, 'openai.responses', 'openai.chat').text()]).toEqual(['所有模型', '所有模型'])
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: ['openai.chat'], model_protocols: [
      { models: ['gpt-image-2'], protocols: ['openai.responses', 'openai.chat', 'openai.images'] }
    ] })
    // Following the exit again.
    await panel.findAll('input[type="radio"]')[0].setValue()
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: ['openai.chat', 'openai.images'], model_protocols: [] })
  })

  it('opens one models panel on the whole card: opening another, across exits or from an entry, shuts it', async () => {
    const { w } = render(openai, { protocols: null, extra_protocols: ['anthropic.messages'] })
    await openModels(w, 'openai.chat')
    await openModels(w, 'openai.responses')
    expect(w.findAll('[data-testid="protocol-models-panel"]')).toHaveLength(1)
    expect(modelsButton(w, 'openai.chat').attributes('aria-expanded')).toBe('false')
    await openModels(w, 'openai.chat', 'anthropic.messages')
    expect([openPanels(w), w.findAll('[data-testid="protocol-models-panel"]').length]).toEqual([['anthropic.messages'], 1])
    await openModels(w, 'openai.chat')
    expect([openPanels(w), w.findAll('[data-testid="protocol-models-panel"]').length]).toEqual([['exit'], 1])
  })

  it('shuts an entry\'s panel when its exit closes it, not to pop open when ticked again', async () => {
    const { w } = render(openai, { protocols: null, extra_protocols: ['anthropic.messages'] })
    await openModels(w, 'openai.chat', 'anthropic.messages')
    await exitBox(w, 'openai.chat').setValue(false)
    await exitBox(w, 'openai.chat').setValue(true)
    await entry(w, 'openai.chat', 'anthropic.messages').setValue(true)
    expect(modelsButton(w, 'openai.chat', 'anthropic.messages').attributes('aria-expanded')).toBe('false')
    expect(w.find('[data-testid="protocol-models-panel"]').exists()).toBe(false)
  })

  it('moves the links of the entries below an open panel down by its height', async () => {
    vi.spyOn(HTMLElement.prototype, 'offsetHeight', 'get').mockReturnValue(120)
    const { w } = render(openai, { protocols: null, extra_protocols: ['anthropic.messages', 'gemini.generate'] })
    expect(linkFrom(w, 'openai.chat', 'gemini.generate')).toBe(flowGeometry(2).entry(1))
    await openModels(w, 'openai.chat', 'anthropic.messages')
    await nextTick()
    const at = flowGeometry(2, { entry: 0, height: 120 })
    expect([linkFrom(w, 'openai.chat', 'anthropic.messages'), linkFrom(w, 'openai.chat', 'gemini.generate')]).toEqual([at.entry(0), at.entry(1)])
    expect(at.entry(1)).toBe(flowGeometry(2).entry(1) + 120)
  })

  it('follows the entry panel open: shut, the links go back; another opened, they move by its height', async () => {
    // The panel under Gemini is 80 high, the one under Anthropic 120.
    vi.spyOn(HTMLElement.prototype, 'offsetHeight', 'get').mockImplementation(function (this: HTMLElement) {
      return this.parentElement?.querySelector('[data-protocol="gemini.generate"]') ? 80 : 120
    })
    const { w } = render(openai, { protocols: null, extra_protocols: ['anthropic.messages', 'gemini.generate'] })
    const links = () => [linkFrom(w, 'openai.chat', 'anthropic.messages'), linkFrom(w, 'openai.chat', 'gemini.generate')]
    const shut = flowGeometry(2)
    await openModels(w, 'openai.chat', 'anthropic.messages')
    await nextTick()
    expect(links()).toEqual([shut.entry(0), shut.entry(1) + 120])
    await modelsButton(w, 'openai.chat', 'anthropic.messages').trigger('click')
    await nextTick()
    expect(links()).toEqual([shut.entry(0), shut.entry(1)])
    await openModels(w, 'openai.chat', 'gemini.generate')
    await nextTick()
    const at = flowGeometry(2, { entry: 1, height: 80 })
    expect(links()).toEqual([at.entry(0), at.entry(1)])
  })

  it('says "chosen models" on an entry set to its own with an empty model list, the fields as they are until one is typed', async () => {
    const { w, editor } = render(codexImages, { protocols: null, extra_protocols: ['openai.chat', 'openai.images'] }, [])
    const saved = editor.binding()
    const panel = await openModels(w, 'openai.responses', 'openai.images')
    await panel.findAll('input[type="radio"]')[1].setValue()
    expect([modelsButton(w, 'openai.responses', 'openai.images').text(), editor.binding()]).toEqual(['指定模型', saved])
    await panel.findAll('input[type="radio"]')[0].setValue()
    expect(modelsButton(w, 'openai.responses', 'openai.images').text()).toBe('所有模型')
  })

  it('shuts an entry\'s panel when the JSON view closes it, not to pop open when ticked again', async () => {
    const { w, editor } = render(openai, { protocols: null, extra_protocols: ['anthropic.messages'] })
    await openModels(w, 'openai.chat', 'anthropic.messages')
    editor.setView('json')
    editor.text.value = editor.text.value.replace(/,?\s*"from": \{"anthropic\.messages": \["\*"\]\}/, '')
    editor.setView('visual')
    await nextTick()
    expect(editor.binding().extra_protocols).toEqual([])
    await entry(w, 'openai.chat', 'anthropic.messages').setValue(true)
    expect(modelsButton(w, 'openai.chat', 'anthropic.messages').attributes('aria-expanded')).toBe('false')
    expect(w.find('[data-testid="protocol-models-panel"]').exists()).toBe(false)
  })

  it('keeps an entry\'s panel open when the JSON view only changes its models', async () => {
    const { w, editor } = render(openai, { protocols: null, extra_protocols: ['anthropic.messages'] }, ['m1', 'm2'])
    await openModels(w, 'openai.chat', 'anthropic.messages')
    editor.setView('json')
    editor.text.value = editor.text.value.replace('"anthropic.messages": ["*"]', '"anthropic.messages": ["m1"]')
    editor.setView('visual')
    await nextTick()
    expect(modelsButton(w, 'openai.chat', 'anthropic.messages').attributes('aria-expanded')).toBe('true')
    expect(w.find('[data-testid="protocol-models-panel"]').exists()).toBe(true)
  })

  it('shows in an entry\'s panel the models it serves out of the choices (old data), to be taken off', async () => {
    const { w, editor } = render(codexImages, { protocols: null, extra_protocols: ['openai.chat'], model_protocols: [
      { models: ['legacy'], protocols: ['openai.responses', 'openai.chat', 'openai.images'] }
    ] }, ['gpt-a'])
    const panel = await openModels(w, 'openai.responses', 'openai.images')
    const chip = (m: string) => panel.findAll('button').find(b => b.text() === m)!
    expect(['gpt-a', 'legacy'].map(m => chip(m).attributes('aria-pressed'))).toEqual(['false', 'true'])
    await chip('gpt-a').trigger('click')
    await chip('legacy').trigger('click')
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: ['openai.chat'], model_protocols: [
      { models: ['gpt-a'], protocols: ['openai.responses', 'openai.chat', 'openai.images'] }
    ] })
  })

  it('counts the models in English as 1 model or 2 models', async () => {
    i18n.global.locale.value = 'en'
    const { w } = render(codexImages, { protocols: null, extra_protocols: ['openai.chat', 'openai.images'] }, ['gpt-5.5', 'gpt-image-2'])
    const panel = await openModels(w, 'openai.responses', 'openai.images')
    await panel.findAll('input[type="radio"]')[1].setValue()
    expect(modelsButton(w, 'openai.responses', 'openai.images').text()).toBe('2 models')
    await panel.findAll('button').find(b => b.text() === 'gpt-5.5')!.trigger('click')
    expect(modelsButton(w, 'openai.responses', 'openai.images').text()).toBe('1 model')
  })
})
