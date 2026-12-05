import { describe, expect, it } from 'vitest'
import { defineComponent, ref } from 'vue'
import { mountPinned } from '@sub2api/ui/testing'
import type { AccountType } from '@/api/types'
import { codex, openai } from './fixtures'
import { useProtocolEdit, type ProtocolEditor } from './useProtocolEdit'

/** The editor state inside a component for an account with `models`, on a wide screen unless `compact`. */
function editorOf(models: string[] = [], compact = false, at: AccountType | null = openai) {
  const type = ref<AccountType | null>(at)
  let editor!: ProtocolEditor
  mountPinned(defineComponent({ setup() { editor = useProtocolEdit(() => type.value, () => models); return () => null } }), {}, { compact })
  return { editor, type }
}
/** The own protocols of the OpenAI fixture, the exits of its flow. */
const OWN = ['openai.chat', 'openai.responses', 'openai.responses_ws', 'openai.embeddings']
const column = (editor: ProtocolEditor, key: string) => [...editor.columns.value.own, ...editor.columns.value.cross].find(c => c.key === key)!

describe('protocol editor state', () => {
  it('starts a new account on every own protocol, no extra one and no rule, saved as null, [] and []', () => {
    const { editor } = editorOf()
    expect(editor.mode.value).toBe('all')
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: [], model_protocols: [] })
    expect(editor.summary.value).toEqual({ open: 4, total: 4, extra: 0, limited: 0 })
    expect(editor.issues.value).toEqual([])
  })

  it('ticks for a new account the extra protocols its plugin suggests, and never for a saved one', () => {
    const { editor } = editorOf([], false, codex)
    editor.setSaved(null)
    expect(editor.extra.value).toEqual(['openai.chat'])
    expect(editor.prefilled.value).toBe(1)
    expect(editor.binding().extra_protocols).toEqual(['openai.chat'])
    expect(editor.defaults.value).toEqual(['openai.responses', 'openai.chat'])
    expect(editor.conversionUsed.value).toBe(true)
    expect(editor.extraDiffers.value).toBe(false)
    // A saved account keeps what it has, an account from before the field nothing.
    editor.setSaved({ extra_protocols: ['anthropic.messages', 'acme.chat'] })
    expect(editor.extra.value).toEqual(['anthropic.messages', 'acme.chat'])
    expect(editor.prefilled.value).toBe(0)
    expect(editor.staleExtra.value).toEqual(['acme.chat'])
    expect(editor.extraDiffers.value).toBe(true)
    editor.setSaved({})
    expect(editor.binding().extra_protocols).toEqual([])
    expect(editor.conversionUsed.value).toBe(false)
    // A type whose plugin suggests nothing has no suggestion to go back to.
    const plain = editorOf().editor
    plain.setSaved({ extra_protocols: ['anthropic.messages'] })
    expect(plain.extraDiffers.value).toBe(false)
  })

  it('follows the suggestion of a new type offering the same protocols, unless the ticks were changed', () => {
    // The same columns as codex, with nothing suggested.
    const plain: AccountType = { ...codex, suggested_protocols: [] }
    const { editor, type } = editorOf([], false, codex)
    editor.setSaved(null)
    type.value = plain
    editor.followSuggestion(codex)
    expect([editor.extra.value, editor.prefilled.value]).toEqual([[], 0])
    type.value = codex
    editor.followSuggestion(plain)
    expect([editor.extra.value, editor.prefilled.value]).toEqual([['openai.chat'], 1])
    // Ticks the user changed stay when the type changes.
    editor.extra.value = [...editor.extra.value, 'anthropic.messages']
    const changed = [...editor.extra.value]
    type.value = plain
    editor.followSuggestion(codex)
    expect([editor.extra.value, editor.prefilled.value]).toEqual([changed, 0])
  })

  it('removes and restores the extra protocols', () => {
    const { editor } = editorOf([], false, codex)
    editor.setSaved({ extra_protocols: ['acme.chat'] })
    editor.removeExtra('acme.chat')
    expect(editor.extra.value).toEqual([])
    editor.resetExtraToSuggested()
    expect(editor.extra.value).toEqual(['openai.chat'])
    expect(editor.extraDiffers.value).toBe(false)
    // With an extra protocol the account serves something, whatever it closes.
    editor.setMode('custom')
    editor.toggleOwn(column(editor, 'openai.responses'))
    expect(editor.issues.value).toEqual([])
    editor.removeExtra('openai.chat')
    expect(editor.issues.value.map(i => i.code)).toEqual(['no_protocol'])
  })

  it('loads an account, the own protocols it chose and its rules by model', () => {
    const { editor } = editorOf()
    editor.setSaved({ protocols: ['openai.chat'], model_protocols: [{ models: ['a', 'b'], protocols: ['openai.chat', 'anthropic.messages'] }] })
    expect(editor.mode.value).toBe('custom')
    expect(editor.protocols.value).toEqual(['openai.chat'])
    expect(editor.rules.value).toEqual({ a: ['openai.chat', 'anthropic.messages'], b: ['openai.chat', 'anthropic.messages'] })
    expect(editor.defaults.value).toEqual(['openai.chat'])
    expect(editor.conversionUsed.value).toBe(true)
    expect(editor.binding()).toEqual({ protocols: ['openai.chat'], extra_protocols: [], model_protocols: [{ models: ['a', 'b'], protocols: ['openai.chat', 'anthropic.messages'] }] })
    editor.setSaved(null)
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: [], model_protocols: [] })
  })

  it('"chosen" starts from every own protocol and "all" remembers what was unticked', () => {
    const { editor } = editorOf()
    editor.toggleOwn(column(editor, 'openai.embeddings'))
    expect(editor.protocols.value).toBeNull()
    editor.setMode('custom')
    expect(editor.protocols.value).toEqual(['openai.chat', 'openai.responses', 'openai.responses_ws', 'openai.embeddings'])
    editor.toggleOwn(column(editor, 'openai.embeddings'))
    editor.toggleOwn(column(editor, 'openai.responses_ws'))
    expect(editor.binding().protocols).toEqual(['openai.chat', 'openai.responses'])
    editor.setMode('all')
    expect(editor.binding().protocols).toBeNull()
    editor.setMode('custom')
    expect(editor.binding().protocols).toEqual(['openai.chat', 'openai.responses'])
    // Every own protocol unticked and no conversion: nothing is served.
    editor.toggleOwn(column(editor, 'openai.chat'))
    editor.toggleOwn(column(editor, 'openai.responses'))
    expect(editor.binding().protocols).toEqual([])
    expect(editor.issues.value.map(i => i.code)).toEqual(['no_protocol'])
  })

  it('opens on the visual view, and again when an account is loaded', () => {
    const { editor } = editorOf(['gpt-5.6'])
    expect(editor.view.value).toBe('visual')
    editor.setView('json')
    editor.setSaved({})
    expect(editor.view.value).toBe('visual')
    // Viewing the JSON without editing it leaves the fields as they were, even ones the flow would write otherwise.
    const saved = { protocols: null, extra_protocols: [], model_protocols: [{ models: ['x'], protocols: ['openai.chat'] }] }
    editor.setSaved(saved)
    editor.setView('json')
    editor.setView('visual')
    expect(editor.binding()).toEqual(saved)
  })

  it('edits the protocols as JSON by exit and leaves the JSON view only once the text parses', () => {
    const { editor } = editorOf(['gpt-5.6'])
    editor.setView('json')
    expect(editor.text.value).toBe(`{\n${OWN.map(k => `  "${k}": {\n    "models": "*"\n  }`).join(',\n')}\n}`)
    editor.text.value = '{"openai.chat": {"models": "*", "from": ["gemini.generate", {"protocol": "anthropic.messages", "models": ["gpt-5.6"]}]}}'
    expect(editor.syncText()).toBe(true)
    expect(editor.mode.value).toBe('custom')
    expect(editor.protocols.value).toEqual(['openai.chat'])
    expect(editor.extra.value).toEqual(['gemini.generate', 'gemini.stream_generate'])
    const parsed = editor.binding()
    editor.text.value = '{"openai.nope": {"models": "*"}}'
    editor.setView('visual')
    expect(editor.view.value).toBe('json')
    expect(editor.textProblem.value).toEqual({ problem: 'unknown', protocol: 'openai.nope' })
    expect(editor.commitPending()).toBe(false)
    // The state keeps the last text that parsed.
    expect(editor.binding()).toEqual(parsed)
    editor.text.value = JSON.stringify(Object.fromEntries(OWN.map(k => [k, { models: '*' }])))
    editor.setView('visual')
    expect(editor.view.value).toBe('visual')
    expect(editor.textProblem.value).toBeNull()
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: [], model_protocols: [] })
    expect(editor.commitPending()).toBe(true)
  })

  it('writes a change of the card into the open JSON view, so its text does not undo it', () => {
    const { editor } = editorOf(['gpt-5.6'])
    editor.setView('json')
    editor.setMode('custom')
    editor.toggleOwn(column(editor, 'openai.embeddings'))
    expect(editor.text.value).not.toContain('"openai.embeddings"')
    expect(editor.commitPending()).toBe(true)
    expect(editor.binding().protocols).toEqual(['openai.chat', 'openai.responses', 'openai.responses_ws'])
    // So is a tick of an entry converted into an exit.
    editor.extra.value = ['anthropic.messages']
    expect(editor.text.value).toContain('"from": ["anthropic.messages"]')
    // A text that parses is rewritten in the flow's form.
    editor.text.value = '{"openai.chat":{"models":"*","from":["anthropic.messages"]},"openai.responses":{"models":"*"}}'
    expect(editor.syncText()).toBe(true)
    expect(editor.text.value).toBe('{\n  "openai.chat": {\n    "models": "*",\n    "from": ["anthropic.messages"]\n  },\n  "openai.responses": {\n    "models": "*"\n  }\n}')
  })

  it('keeps a JSON text that does not parse while the card changes, until it is corrected', () => {
    const { editor } = editorOf(['gpt-5.6'])
    editor.setView('json')
    const broken = '{"openai.chat": {"models": "*"},}'
    editor.text.value = broken
    expect(editor.syncText()).toBe(false)
    editor.setMode('custom')
    editor.toggleOwn(column(editor, 'openai.embeddings'))
    expect(editor.text.value).toBe(broken)
    expect(editor.textProblem.value).toEqual({ problem: 'json' })
    expect(editor.commitPending()).toBe(false)
    // Corrected, the text is the state again and is rewritten in the flow's form.
    editor.text.value = '{"openai.chat": {"models": "*"}}'
    expect(editor.syncText()).toBe(true)
    expect(editor.binding().protocols).toEqual(['openai.chat'])
    expect(editor.text.value).toBe('{\n  "openai.chat": {\n    "models": "*"\n  }\n}')
  })

  it('gives the account\'s models, and reads and sets the three fields as one state', () => {
    const { editor } = editorOf(['gpt-5.6'])
    expect(editor.models.value).toEqual(['gpt-5.6'])
    const s = { protocols: ['openai.chat'], extra: ['anthropic.messages'], rules: { 'gpt-5.6': ['openai.chat'] } }
    editor.setState(s)
    expect(editor.mode.value).toBe('custom')
    expect(editor.state()).toEqual(s)
    editor.setState({ ...s, protocols: null })
    expect(editor.binding().protocols).toBeNull()
  })

  it('follows the account type: other columns, and nothing checked for a type that is gone', () => {
    const { editor, type } = editorOf()
    editor.setSaved({ protocols: [] })
    expect(editor.issues.value.map(i => i.code)).toEqual(['no_protocol'])
    type.value = codex
    expect(editor.columns.value.own.map(c => c.key)).toEqual(['openai.responses'])
    expect(editor.columns.value.cross.map(c => c.key)).toEqual(['openai.chat', 'anthropic.messages'])
    type.value = null
    expect(editor.columns.value).toEqual({ own: [], cross: [] })
    expect(editor.issues.value).toEqual([])
  })
})
