import { afterEach, describe, expect, it } from 'vitest'
import { h, nextTick } from 'vue'
import { enableAutoUnmount } from '@vue/test-utils'
import type { AccountType } from '@/api/types'
import { codex, codexImages, ep, mountEditor, openai, type, type Saved } from './fixtures'
import { fromFlow, parseFlow, type FlowDoc } from './flowJSON'
import { useProtocolScope } from './useProtocolScope'

enableAutoUnmount(afterEach)

/** The card's state over an editor loaded with `saved`, and a column by key. */
function scopeOf(accountType: AccountType, saved: Saved = null, models = ['gpt-a', 'gpt-b']) {
  const { editor } = mountEditor(() => h('div'), { accountType, saved, models })
  const scope = useProtocolScope(editor, () => models)
  const col = (key: string) => [...editor.columns.value.own, ...editor.columns.value.cross].find(c => c.key === key)!
  return { editor, scope, col }
}

describe('protocol card state', () => {
  it('closing an exit closes what is converted into it, opening it serves every model', () => {
    const { editor, scope, col } = scopeOf(openai, { protocols: null, extra_protocols: ['anthropic.messages', 'gemini.generate'] })
    scope.setExit(col('openai.chat'), 'off')
    expect(editor.binding()).toEqual({ protocols: ['openai.responses', 'openai.responses_ws', 'openai.embeddings'], extra_protocols: [], model_protocols: [] })
    expect(scope.scopeOf(col('anthropic.messages'))).toBe('off')
    scope.setExit(col('openai.chat'), 'all')
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: [], model_protocols: [] })
  })

  it('limits an exit and the entries ticked into it to the same models, and back to all', () => {
    const { editor, scope, col } = scopeOf(openai, { protocols: null, extra_protocols: ['anthropic.messages'] })
    const chat = col('openai.chat')
    scope.setExit(chat, 'some')
    scope.setExitModels(chat, ['gpt-a'])
    expect(scope.served(chat)).toEqual(['gpt-a'])
    expect(scope.scopeOf(col('anthropic.messages'))).toBe('some')
    expect(scope.served(col('anthropic.messages'))).toEqual(['gpt-a'])
    // An entry left unticked does not follow.
    expect(scope.scopeOf(col('gemini.generate'))).toBe('off')
    // The other models ("*") lose both; extra_protocols no longer holds the entry.
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: [], model_protocols: [
      { models: ['gpt-a'], protocols: ['openai.chat', 'openai.responses', 'openai.responses_ws', 'openai.embeddings', 'anthropic.messages'] },
      { models: ['*'], protocols: ['openai.responses', 'openai.responses_ws', 'openai.embeddings'] }
    ] })
    scope.setExit(chat, 'all')
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: ['anthropic.messages'], model_protocols: [] })
  })

  it('ticks an entry for the models of its exit, and unticks it from both fields', () => {
    const { editor, scope, col } = scopeOf(openai)
    const anthropic = col('anthropic.messages')
    scope.tickEntry(anthropic, true)
    expect(editor.binding().extra_protocols).toEqual(['anthropic.messages'])
    scope.tickEntry(anthropic, false)
    scope.setExit(col('openai.chat'), 'some')
    scope.setExitModels(col('openai.chat'), ['gpt-b'])
    scope.tickEntry(anthropic, true)
    expect(editor.binding().extra_protocols).toEqual([])
    expect(scope.served(anthropic)).toEqual(['gpt-b'])
    scope.tickEntry(anthropic, false)
    expect(scope.scopeOf(anthropic)).toBe('off')
    expect(editor.binding().model_protocols.flatMap(r => r.protocols)).not.toContain('anthropic.messages')
  })

  it('does not limit the only open exit to chosen models', () => {
    const { editor, scope, col } = scopeOf(codex)
    const responses = col('openai.responses')
    expect(scope.onlyExit(responses)).toBe(true)
    scope.setExit(responses, 'some')
    expect(scope.scopeOf(responses)).toBe('all')
    expect(editor.binding().model_protocols).toEqual([])
    // With several exits, it is the only one once the others are closed.
    const many = scopeOf(openai)
    expect(many.scope.onlyExit(many.col('openai.chat'))).toBe(false)
    for (const key of ['openai.responses', 'openai.responses_ws', 'openai.embeddings']) many.scope.setExit(many.col(key), 'off')
    expect(many.scope.onlyExit(many.col('openai.chat'))).toBe(true)
  })

  it('gives the exit left the only one open every model again, with what is converted into it', () => {
    const { editor, scope, col } = scopeOf(openai, { protocols: ['openai.chat', 'openai.responses'], extra_protocols: ['anthropic.messages'] })
    const [chat, responses, anthropic] = ['openai.chat', 'openai.responses', 'anthropic.messages'].map(col)
    scope.setExit(chat, 'some')
    scope.setExitModels(chat, ['gpt-a'])
    expect([scope.scopeOf(chat), scope.scopeOf(anthropic)]).toEqual(['some', 'some'])
    scope.setExit(responses, 'off')
    expect([scope.scopeOf(chat), scope.scopeOf(anthropic)]).toEqual(['all', 'all'])
    expect(editor.binding()).toEqual({ protocols: ['openai.chat'], extra_protocols: ['anthropic.messages'], model_protocols: [] })
  })

  it('tells whether a protocol is on', () => {
    const { scope, col } = scopeOf(codex, { protocols: null, extra_protocols: ['openai.chat'] })
    expect(['openai.responses', 'openai.chat', 'anthropic.messages'].map(k => scope.isOn(col(k)))).toEqual([true, true, false])
  })

  it('shows an only exit saved for chosen models as it is and lets it go back to all', () => {
    const { editor, scope, col } = scopeOf(codex, { protocols: null, extra_protocols: [], model_protocols: [{ models: ['gpt-a'], protocols: ['openai.responses'] }, { models: ['*'], protocols: ['openai.chat'] }] })
    const responses = col('openai.responses')
    expect(scope.scopeOf(responses)).toBe('some')
    expect(scope.served(responses)).toEqual(['gpt-a'])
    scope.setExit(responses, 'all')
    expect(scope.scopeOf(responses)).toBe('all')
    expect(editor.binding().model_protocols.some(r => r.models.includes('*') && !r.protocols.includes('openai.responses'))).toBe(false)
  })

  it('lists a conversion into no exit of the type apart, ticked for every model', () => {
    const odd = type(['openai'], [ep('openai.responses', true), ep('openai.chat', false, 'good', ['openai.chat', 'openai.responses']), ep('acme.chat', false, 'fair', ['acme.chat', 'openai.images'])])
    const { editor, scope, col } = scopeOf(odd)
    expect(scope.orphans.value.map(c => c.key)).toEqual(['acme.chat'])
    expect(scope.into(col('openai.responses')).map(c => c.key)).toEqual(['openai.chat'])
    scope.tickEntry(col('acme.chat'), true)
    expect(editor.binding().extra_protocols).toEqual(['acme.chat'])
  })

  it('limits a converted entry to models of its own, other entries and the exit left as they are', () => {
    const { editor, scope, col } = scopeOf(codexImages, { protocols: null, extra_protocols: ['openai.chat', 'openai.images'] }, ['gpt-5.5', 'gpt-image-2'])
    const [responses, chat, images] = ['openai.responses', 'openai.chat', 'openai.images'].map(col)
    expect(scope.follows(images)).toBe(true)
    expect(scope.entryChoices(images)).toEqual(['gpt-5.5', 'gpt-image-2'])
    scope.pinEntry(images)
    // Set to its own models, it no longer follows though they are still the exit's.
    expect(scope.follows(images)).toBe(false)
    scope.setEntryModels(images, ['gpt-image-2'])
    expect([scope.scopeOf(responses), scope.scopeOf(chat), scope.scopeOf(images)]).toEqual(['all', 'all', 'some'])
    // The only exit still serves every model, so the entry may be limited.
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: ['openai.chat'], model_protocols: [
      { models: ['gpt-image-2'], protocols: ['openai.responses', 'openai.chat', 'openai.images'] }
    ] })
    scope.tickEntry(images, true)
    expect(scope.follows(images)).toBe(true)
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: ['openai.chat', 'openai.images'], model_protocols: [] })
  })

  it('closes an entry whose own models are all taken off', () => {
    const { editor, scope, col } = scopeOf(codexImages, { protocols: null, extra_protocols: ['openai.images'] }, ['gpt-5.5', 'gpt-image-2'])
    const images = col('openai.images')
    scope.setEntryModels(images, ['gpt-image-2'])
    scope.setEntryModels(images, [])
    expect(scope.isOn(images)).toBe(false)
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: [], model_protocols: [] })
  })

  it('moves the entries with their exit: following ones take its models, others keep what of theirs it still serves', () => {
    const { scope, col } = scopeOf(openai, { protocols: null, extra_protocols: ['anthropic.messages', 'gemini.generate'] }, ['gpt-a', 'gpt-b', 'gpt-c'])
    const [chat, anthropic, gemini] = ['openai.chat', 'anthropic.messages', 'gemini.generate'].map(col)
    scope.setEntryModels(gemini, ['gpt-a', 'gpt-b'])
    scope.setExit(chat, 'some')
    expect([scope.served(anthropic), scope.served(gemini)]).toEqual([['gpt-a', 'gpt-b', 'gpt-c'], ['gpt-a', 'gpt-b']])
    expect(scope.entryChoices(gemini)).toEqual(['gpt-a', 'gpt-b', 'gpt-c'])
    scope.setExitModels(chat, ['gpt-b', 'gpt-c'])
    expect([scope.served(anthropic), scope.served(gemini)]).toEqual([['gpt-b', 'gpt-c'], ['gpt-b']])
    expect(scope.entryChoices(gemini)).toEqual(['gpt-b', 'gpt-c'])
    // Nothing of its own left: the entry is closed, the following one goes on.
    scope.setExitModels(chat, ['gpt-c'])
    expect([scope.served(anthropic), scope.isOn(gemini)]).toEqual([['gpt-c'], false])
    scope.setExit(chat, 'all')
    expect(scope.scopeOf(anthropic)).toBe('all')
  })

  it('keeps an entry\'s own models when its exit goes back to every model', () => {
    const { scope, col } = scopeOf(openai, { protocols: null, extra_protocols: ['gemini.generate'] })
    const [chat, gemini] = ['openai.chat', 'gemini.generate'].map(col)
    scope.setExit(chat, 'some')
    scope.setExitModels(chat, ['gpt-a', 'gpt-b'])
    scope.setEntryModels(gemini, ['gpt-a'])
    scope.setExit(chat, 'all')
    expect([scope.scopeOf(gemini), scope.served(gemini)]).toEqual(['some', ['gpt-a']])
    expect(scope.follows(gemini)).toBe(false)
  })

  it('writes an entry given only gpt-image-2 into the JSON text and reads it back the same', () => {
    const models = ['gpt-5.5', 'gpt-image-2']
    const { editor, scope, col } = scopeOf(codexImages, { protocols: null, extra_protocols: ['openai.chat'] }, models)
    const images = col('openai.images')
    scope.tickEntry(images, true)
    scope.pinEntry(images)
    scope.setEntryModels(images, ['gpt-image-2'])
    const saved = editor.binding()
    editor.setView('json')
    expect(editor.text.value).toContain('"from": {"openai.chat": ["*"], "openai.images": ["gpt-image-2"]}')
    // Read from scratch, the text stands for the same fields.
    expect(fromFlow(editor.columns.value, parseFlow(editor.text.value) as FlowDoc, { protocols: null, extra: [], rules: {} }, models)).toEqual(editor.state())
    editor.setView('visual')
    expect(editor.binding()).toEqual(saved)
    expect(scope.served(images)).toEqual(['gpt-image-2'])
  })

  it('sets an entry to its own models with an empty model list only once a model is chosen', () => {
    const { editor, scope, col } = scopeOf(codexImages, { protocols: null, extra_protocols: ['openai.chat', 'openai.images'] }, [])
    const images = col('openai.images')
    const saved = editor.binding()
    scope.pinEntry(images)
    // Nothing to start from: the fields stay as they are, the panel goes to choosing.
    expect([editor.binding(), scope.isOn(images), scope.follows(images)]).toEqual([saved, true, false])
    scope.setEntryModels(images, ['gpt-image-2'])
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: ['openai.chat'], model_protocols: [
      { models: ['gpt-image-2'], protocols: ['openai.responses', 'openai.chat', 'openai.images'] }
    ] })
    expect([scope.scopeOf(images), scope.served(images)]).toEqual(['some', ['gpt-image-2']])
  })

  it('keeps one models panel open on the card, shut when its protocol is closed', async () => {
    const { scope, col } = scopeOf(openai, { protocols: null, extra_protocols: ['anthropic.messages'] })
    const [chat, responses, anthropic] = ['openai.chat', 'openai.responses', 'anthropic.messages'].map(col)
    const open = () => [chat, responses, anthropic].filter(scope.panelOpen).map(c => c.key)
    scope.setPanelOpen(chat, true)
    scope.setPanelOpen(responses, true)
    expect(open()).toEqual(['openai.responses'])
    scope.setPanelOpen(anthropic, true)
    expect(open()).toEqual(['anthropic.messages'])
    // Shutting another panel leaves the open one.
    scope.setPanelOpen(responses, false)
    expect(open()).toEqual(['anthropic.messages'])
    // Closed with its exit (no model of its own left), the entry's panel does not open again when it is ticked.
    scope.setEntryModels(anthropic, ['gpt-a'])
    scope.setExit(chat, 'some')
    scope.setExitModels(chat, ['gpt-b'])
    expect(scope.isOn(anthropic)).toBe(false)
    await nextTick()
    scope.tickEntry(anthropic, true)
    expect(open()).toEqual([])
  })
})
