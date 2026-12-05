import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { h, nextTick } from 'vue'
import { createPinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { enableAutoUnmount, type VueWrapper } from '@vue/test-utils'
import type { Account, AccountType } from '@/api/types'
import { i18n } from '@/i18n'
import ExtraProtocolsField from './ExtraProtocolsField.vue'
import { codex, CORE, ep, mountEditor, selectable, type } from './fixtures'

// The platform list falls back to the built-in catalog.
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { get: vi.fn().mockRejectedValue(new Error('offline')) } }))
enableAutoUnmount(afterEach)

const CODEC = { provider: '_acme__codec', version: '1.2.0', third_party: true }
/** A Codex-like type: chat (suggested, lossy) and images of its platform, Messages and a plugin's protocol of the others. */
const wide = type(['openai'], [ep('openai.responses', true)], {
  suggested_protocols: ['openai.chat'],
  selectable_protocols: [
    selectable('openai.chat', 'openai.responses', 'good', { suggested: true, lossy_hints: ['stop/seed 等采样参数不支持', 'logprobs 不返回', 'n > 1 不支持'] }),
    selectable('openai.images', 'openai.responses', 'fair'),
    selectable('anthropic.messages', 'openai.responses', 'fair', { lossy_hints: ['思考内容的签名跨平台不保留'] }),
    selectable('acme.chat', 'openai.responses', 'fair', { label: { en: 'Acme Chat', zh: 'Acme 对话' }, inbound: CODEC, outbound: CORE })
  ]
})

type Saved = Pick<Account, 'protocols' | 'model_protocols' | 'extra_protocols'> | null
const router = () => createRouter({ history: createMemoryHistory(), routes: [{ path: '/:all(.*)', component: { render: () => null } }] })
const render = (saved: Saved = null, accountType: AccountType = wide, props: { errors?: string[]; disabled?: boolean } = {}) =>
  mountEditor(editor => h(ExtraProtocolsField, { editor, platforms: accountType.platforms.map(p => p.id), ...props }), { saved, accountType, plugins: [createPinia(), router()] })
const rows = (w: VueWrapper) => w.findAll('li[data-protocol]')
const row = (w: VueWrapper, protocol: string) => w.get(`li[data-protocol="${protocol}"]`)
const ticked = (w: VueWrapper) => rows(w).filter(r => (r.get('input').element as HTMLInputElement).checked).map(r => r.attributes('data-protocol'))
const has = (w: VueWrapper, id: string) => w.find(`[data-testid="${id}"]`).exists()

describe('extra protocols of an account', () => {
  beforeEach(() => {
    i18n.global.locale.value = 'zh'
  })

  it('lists what a conversion serves in the server\'s order, the type\'s own platform first', () => {
    const { w } = render({})
    expect(w.findAll('section').map(s => [s.attributes('data-group'), s.get('h4').text(), s.findAll('li[data-protocol]').map(r => r.attributes('data-protocol'))])).toEqual([
      ['sameFamily', '同平台', ['openai.chat', 'openai.images']],
      ['otherFamily', '其他平台', ['anthropic.messages', 'acme.chat']]
    ])
    // A type converting nothing of its own platform has the one group.
    expect(render({}, type(['gemini'], [ep('gemini.generate', true), ep('openai.chat', false, 'fair', ['openai.chat', 'gemini.generate'])])).w.findAll('section').map(s => s.attributes('data-group'))).toEqual(['otherFamily'])
  })

  it('goes by domain when the conversions carry more than one, then by platform', () => {
    const gem = type(['gemini'], [ep('gemini.generate', true)], {
      selectable_protocols: [
        selectable('openai.embeddings', 'gemini.batch_embed', 'fair', { domain: 'embeddings' }),
        selectable('openai.chat', 'gemini.generate', 'fair', { domain: 'chat' }),
        selectable('openai.images', 'gemini.generate', 'fair', { domain: 'images' }),
        selectable('gemini.embed', 'gemini.batch_embed', 'fair', { family: 'gemini', domain: 'embeddings' }),
        selectable('openai.responses_ws', 'gemini.generate', 'fair', { domain: 'chat' })
      ]
    })
    const { w } = render({}, gem)
    expect(w.findAll('[data-domain]').map(d => [d.attributes('data-domain'), d.find('[data-testid="extra-protocols-domain"]').text(), d.findAll('section').map(s => [s.attributes('data-group'), s.findAll('li[data-protocol]').map(r => r.attributes('data-protocol'))])])).toEqual([
      ['chat', '对话', [['otherFamily', ['openai.chat', 'openai.responses_ws']]]],
      ['images', '生图', [['otherFamily', ['openai.images']]]],
      ['embeddings', '嵌入', [['sameFamily', ['gemini.embed']], ['otherFamily', ['openai.embeddings']]]]
    ])
    // One domain: no domain titles (the wide type's conversions say none).
    expect(has(render({}).w, 'extra-protocols-domain')).toBe(false)
  })

  it('says of each what it is sent as, how well, who suggests it and who converts it', () => {
    const { w } = render({})
    const chat = row(w, 'openai.chat')
    expect(chat.get('label').text()).toBe('OpenAI Chat Completions')
    expect(chat.get('[data-testid="extra-protocol-target"]').text()).toBe('→ Responses')
    expect(chat.get('[data-testid="conversion-grade"]').text()).toBe('良好')
    expect(chat.get('[data-testid="extra-protocol-suggested"]').text()).toBe('插件建议')
    expect(chat.find('[data-testid="extra-protocol-third-party"]').exists()).toBe(false)
    expect(chat.get('[data-testid="extra-protocol-converter"]').text()).toBe('转换器：内置')
    expect(row(w, 'openai.images').find('[data-testid="extra-protocol-suggested"]').exists()).toBe(false)
    // A plugin's converter: named by side, linked to the plugin, marked as third party; the server's label names its protocol.
    const acme = row(w, 'acme.chat')
    expect(acme.get('label').text()).toBe('Acme 对话')
    expect(acme.get('[data-testid="extra-protocol-third-party"]').text()).toBe('第三方')
    expect(acme.get('[data-testid="extra-protocol-converter"]').text().replace(/\s+/g, ' ')).toBe('转换器： 入站 _acme__codec v1.2.0 · 出站 内置')
    expect(acme.get('[data-side="inbound"] a').attributes('href')).toBe('/plugins/_acme__codec')
    expect(acme.find('[data-side="outbound"] a').exists()).toBe(false)
  })

  it('shows what the converter says is lost: the first line, the others behind a toggle', async () => {
    const { w } = render({})
    const chat = row(w, 'openai.chat').get('[data-testid="extra-protocol-lossy"]')
    expect(chat.get('p').text()).toBe('有损：stop/seed 等采样参数不支持')
    const toggle = chat.get('button')
    expect(toggle.text()).toBe('还有 2 条')
    await toggle.trigger('click')
    expect(chat.findAll('li').map(l => l.text())).toEqual(['logprobs 不返回', 'n > 1 不支持'])
    // One line needs no toggle; none shows nothing.
    expect(row(w, 'anthropic.messages').get('[data-testid="extra-protocol-lossy"]').find('button').exists()).toBe(false)
    expect(row(w, 'openai.images').find('[data-testid="extra-protocol-lossy"]').exists()).toBe(false)
  })

  it('ticks for a new account what the plugin suggests and says so, and nothing for a saved one', async () => {
    const fresh = render(null)
    expect(ticked(fresh.w)).toEqual(['openai.chat'])
    expect(fresh.w.get('[data-testid="extra-protocols-prefilled"]').text()).toBe('已按插件建议预先勾选 1 项，可以修改')
    expect(has(fresh.w, 'extra-protocols-reset')).toBe(false)
    // Once the ticks differ from the suggestion the note no longer holds; resetting brings it back.
    fresh.editor.toggleExtra(fresh.editor.columns.value.cross.find(c => c.key === 'openai.chat')!)
    await nextTick()
    expect(has(fresh.w, 'extra-protocols-prefilled')).toBe(false)
    await fresh.w.get('[data-testid="extra-protocols-reset"]').trigger('click')
    expect(has(fresh.w, 'extra-protocols-prefilled')).toBe(true)
    const saved = render({ extra_protocols: ['anthropic.messages'] })
    expect(ticked(saved.w)).toEqual(['anthropic.messages'])
    expect(has(saved.w, 'extra-protocols-prefilled')).toBe(false)
    // Nothing is suggested for a type whose plugin suggests nothing.
    expect(has(render(null, type(['openai'], [ep('openai.responses', true), ep('anthropic.messages', false, 'fair')])).w, 'extra-protocols-prefilled')).toBe(false)
  })

  it('ticks and unticks a protocol, and restores the plugin\'s suggestion once the ticks differ from it', async () => {
    const { w, editor } = render(null)
    await row(w, 'anthropic.messages').get('input').setValue(true)
    await row(w, 'openai.chat').get('input').setValue(false)
    expect(editor.binding().extra_protocols).toEqual(['anthropic.messages'])
    const reset = w.get('[data-testid="extra-protocols-reset"]')
    expect(reset.text()).toBe('恢复插件建议值')
    await reset.trigger('click')
    expect(editor.binding().extra_protocols).toEqual(['openai.chat'])
    expect(has(w, 'extra-protocols-reset')).toBe(false)
  })

  it('lists a ticked protocol no conversion serves now apart from the rows, to keep or to remove', async () => {
    const { w, editor } = render({ extra_protocols: ['openai.chat', 'gemini.generate'] })
    expect(rows(w)).toHaveLength(4)
    const stale = w.get('[data-testid="extra-protocols-stale"]')
    expect(stale.text()).toContain('已勾选但当前没有可用的转换器（转换器恢复后会自动生效）：')
    expect(stale.findAll('[data-protocol]').map(c => c.attributes('data-protocol'))).toEqual(['gemini.generate'])
    // Kept unless removed: it works again when its converter is back.
    expect(editor.binding().extra_protocols).toEqual(['openai.chat', 'gemini.generate'])
    await stale.get('[data-protocol="gemini.generate"] button').trigger('click')
    expect(editor.binding().extra_protocols).toEqual(['openai.chat'])
    expect(has(w, 'extra-protocols-stale')).toBe(false)
  })

  it('says when the model rules leave the ticks without effect, for every model or for some', async () => {
    const some = render({ extra_protocols: ['openai.chat'], model_protocols: [{ models: ['a', 'b'], protocols: ['openai.responses'] }] })
    expect(some.w.get('[data-testid="extra-protocols-overridden-some"]').text()).toBe('有 2 个模型另有协议限定，它们不受这里的勾选影响。')
    expect(has(some.w, 'extra-protocols-overridden-all')).toBe(false)
    const all = render({ extra_protocols: ['openai.chat'], model_protocols: [{ models: ['*'], protocols: ['openai.responses'] }, { models: ['a'], protocols: ['openai.responses'] }] })
    const alert = all.w.get('[data-testid="extra-protocols-overridden-all"]')
    expect(alert.text()).toContain('“其余模型”规则已经限定了协议，这里的勾选对所有模型都不起作用。')
    expect(has(all.w, 'extra-protocols-overridden-some')).toBe(false)
    await alert.get('button').trigger('click')
    expect(all.w.getComponent(ExtraProtocolsField).emitted('show-rules')).toHaveLength(1)
    // Nothing ticked, or no rule: nothing to say.
    const none = render({ model_protocols: [{ models: ['*'], protocols: ['openai.responses'] }] })
    expect([has(none.w, 'extra-protocols-overridden-all'), has(none.w, 'extra-protocols-overridden-some')]).toEqual([false, false])
    expect(has(render({ extra_protocols: ['openai.chat'] }).w, 'extra-protocols-overridden-some')).toBe(false)
  })

  it('says so when the type has nothing to open, and shows the server errors of the field', () => {
    const bare = render({}, type(['video'], [ep('video.generate', true)]))
    expect(bare.w.get('[data-testid="extra-protocols-none"]').text()).toBe('这个账号类型目前没有可以经转换开放的协议。安装提供转换器的插件后会出现在这里。')
    expect(rows(bare.w)).toHaveLength(0)
    expect(render({}, wide, { errors: ['Acme 对话 当前没有可用的转换器'] }).w.findAll('[data-testid="extra-protocols-error"]').map(e => e.text())).toEqual(['Acme 对话 当前没有可用的转换器'])
  })

  it('greys every control while disabled', () => {
    const { w } = render({ extra_protocols: ['anthropic.messages', 'gemini.generate'] }, wide, { disabled: true })
    expect(rows(w).every(r => r.get('input').attributes('disabled') !== undefined)).toBe(true)
    expect(w.get('[data-testid="extra-protocols-reset"]').attributes('disabled')).toBeDefined()
    expect(w.get('[data-testid="extra-protocols-stale"] [data-protocol="gemini.generate"] button').attributes('disabled')).toBeDefined()
  })

  it('reads the suggestion of the Codex fixture', () => {
    expect(ticked(render(null, codex).w)).toEqual(['openai.chat'])
  })
})
