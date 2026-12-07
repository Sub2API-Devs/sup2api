import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { h } from 'vue'
import { enableAutoUnmount, flushPromises, type VueWrapper } from '@vue/test-utils'
import type { AccountType } from '@/api/types'
import { i18n } from '@/i18n'
import { codex, codexRules, ep, mountEditor, openai, type, type Saved } from './fixtures'
import ProtocolsCard from './ProtocolsCard.vue'

// The platform list falls back to the built-in catalog.
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { get: vi.fn().mockRejectedValue(new Error('offline')) } }))
enableAutoUnmount(afterEach)

const render = (accountType: AccountType, saved: Saved = { protocols: null, extra_protocols: [] }, errors: Record<string, string> = {}) =>
  mountEditor(editor => h(ProtocolsCard, { editor, errors }), { accountType, saved, models: ['gpt-a'] })
const toJSON = async (w: VueWrapper) => {
  await w.get('[data-testid="protocols-view"]').findAll('input[type="radio"]')[1].setValue()
  return w.get('[data-testid="protocols-json"]')
}
/** A type with a conversion into a protocol it does not declare. */
const orphaned = type(['openai'], [ep('openai.responses', true), ep('acme.chat', false, 'fair', ['acme.chat', 'openai.images'])])

describe('the protocol card', () => {
  beforeEach(() => {
    i18n.global.locale.value = 'zh'
  })

  it('draws a flow per exit under one head', () => {
    const { w } = render(openai)
    expect(w.findAll('[data-testid="protocol-flow"]').map(f => f.attributes('data-exit'))).toEqual(['openai.chat', 'openai.responses', 'openai.responses_ws', 'openai.embeddings'])
    expect(w.get('[data-testid="protocol-flow-head"]').text()).toBe('入口 · 客户端调用通用协议出口 · 发往上游')
    expect(w.find('[data-testid="protocol-orphans"]').exists()).toBe(false)
  })

  it('says a new account ticked what the plugin suggests, and puts changed ticks back to the suggestion', async () => {
    const { w, editor } = render(codex, null)
    expect(w.get('[data-testid="protocols-prefilled"]').text()).toBe('已按插件建议预先勾选 1 项，可以修改')
    expect(w.find('[data-testid="protocols-reset-suggested"]').exists()).toBe(false)
    await w.get('[data-protocol="openai.chat"] input').setValue(false)
    await w.get('[data-protocol="anthropic.messages"] input').setValue(true)
    await w.get('[data-testid="protocols-reset-suggested"]').trigger('click')
    expect(editor.binding().extra_protocols).toEqual(['openai.chat'])
    expect(w.find('[data-testid="protocols-reset-suggested"]').exists()).toBe(false)
    // A saved account was given nothing: no hint; ticks unlike the suggestion can still go back to it.
    const saved = render(codex)
    expect(saved.w.find('[data-testid="protocols-prefilled"]').exists()).toBe(false)
    expect(saved.w.find('[data-testid="protocols-reset-suggested"]').exists()).toBe(true)
  })

  it('counts the model rules its plugin suggests among what a new account was given, and puts a changed rule back', async () => {
    const { w, editor } = mountEditor(e => h(ProtocolsCard, { editor: e, errors: {} }), { accountType: codexRules, saved: null, models: ['gpt-5.5', 'gpt-image-2'] })
    expect(w.get('[data-testid="protocols-prefilled"]').text()).toBe('已按插件建议预先勾选 2 项，可以修改')
    expect(w.find('[data-testid="protocols-reset-suggested"]').exists()).toBe(false)
    editor.rules.value = {}
    await flushPromises()
    await w.get('[data-testid="protocols-reset-suggested"]').trigger('click')
    expect(editor.binding().model_protocols).toEqual([{ models: ['gpt-image-2'], protocols: ['openai.images'] }])
  })

  it('lists a conversion into no exit apart, only to tick or untick', async () => {
    const { w, editor } = render(orphaned)
    const orphans = w.get('[data-testid="protocol-orphans"]')
    expect(orphans.findAll('[data-protocol]').map(e => e.attributes('data-protocol'))).toEqual(['acme.chat'])
    expect(orphans.find('[data-testid="protocol-models"]').exists()).toBe(false)
    await orphans.get('input').setValue(true)
    expect(editor.binding().extra_protocols).toEqual(['acme.chat'])
    await orphans.get('input').setValue(false)
    expect(editor.binding().extra_protocols).toEqual([])
  })

  it('warns of own protocols the type no longer declares and of ticks no converter serves, each only to remove', async () => {
    const { w, editor } = render(codex, { protocols: ['openai.responses', 'openai.gone'], extra_protocols: ['openai.chat', 'acme.chat'] })
    const unknown = w.get('[data-testid="protocols-unknown"]')
    const stale = w.get('[data-testid="protocols-stale"]')
    expect(unknown.get('[data-protocol]').attributes('data-protocol')).toBe('openai.gone')
    expect(stale.get('[data-protocol]').attributes('data-protocol')).toBe('acme.chat')
    await unknown.get('[data-protocol="openai.gone"] button').trigger('click')
    await stale.get('[data-protocol="acme.chat"] button').trigger('click')
    expect(editor.binding()).toEqual({ protocols: ['openai.responses'], extra_protocols: ['openai.chat'], model_protocols: [] })
    expect(w.find('[data-testid="protocols-unknown"]').exists()).toBe(false)
    expect(w.find('[data-testid="protocols-stale"]').exists()).toBe(false)
  })

  it('shows the flow as JSON by exit, and takes it back', async () => {
    const { w, editor } = render(codex, { protocols: null, extra_protocols: ['openai.chat'] })
    const json = await toJSON(w)
    expect(w.find('[data-testid="protocol-flow"]').exists()).toBe(false)
    expect(JSON.parse((json.element as HTMLTextAreaElement).value)).toEqual({ 'openai.responses': { models: ['*'], from: { 'openai.chat': ['*'] } } })
    // The hint shows the entries as written.
    expect(w.text()).toContain('{"openai.chat": ["*"], "openai.images": ["gpt-image-2"]}')
    await json.setValue('{"openai.responses": {"models": ["*"], "from": {"anthropic.messages": ["*"]}}}')
    await json.trigger('blur')
    expect(editor.binding().extra_protocols).toEqual(['anthropic.messages'])
  })

  it('keeps a JSON text it cannot read, saying why', async () => {
    const { w, editor } = render(codex)
    const json = await toJSON(w)
    await json.setValue('{"acme.chat": {"models": ["*"]}}')
    await json.trigger('blur')
    expect(w.text()).toContain('不认识的协议：acme.chat')
    expect(editor.view.value).toBe('json')
    await w.get('[data-testid="protocols-view"]').findAll('input[type="radio"]')[0].setValue()
    expect(editor.view.value).toBe('json')
  })

  it('does not take chosen models for the only exit from the JSON view, and says why', async () => {
    const { w, editor } = render(codex)
    const json = await toJSON(w)
    await json.setValue('{"openai.responses": {"models": ["gpt-a"]}}')
    await json.trigger('blur')
    expect(w.text()).toContain('只剩一个出口时不能指定模型，请改账号的模型列表')
    expect(editor.binding().model_protocols).toEqual([])
  })

  it('shows the server errors of the three fields under the card', () => {
    const { w } = render(openai, { protocols: null, extra_protocols: [], model_protocols: [{ models: ['gpt-a'], protocols: ['openai.chat'] }] }, {
      'protocols[0]': 'bad protocol',
      'model_protocols[0].protocols[0]': '不能服务此协议'
    })
    const lines = w.findAll('[data-testid="protocols-error"]').map(l => l.text())
    expect(lines).toHaveLength(2)
    expect(lines[0]).toContain('bad protocol')
    expect(lines[1]).toBe('第 1 条（gpt-a）：不能服务此协议')
  })
})
