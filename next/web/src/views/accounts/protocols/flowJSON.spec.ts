import { describe, expect, it } from 'vitest'
import { ep, type } from './fixtures'
import { flowText, fromFlow, isFlowProblem, parseFlow, toFlow, type FlowDoc } from './flowJSON'
import { protocolColumns, REST, type ProtocolColumns } from './protocolBinding'
import { withScope, withServedModels, type ScopeState } from './protocolScope'

const via = (protocol: string, exit: string, grade: 'good' | 'fair' = 'fair') => ep(protocol, false, grade, [protocol, exit])
/** A Codex-like type: one exit, Responses; chat, images, Anthropic and Gemini converted into it. */
const codex = protocolColumns(type(['openai'], [
  ep('openai.responses', true),
  via('openai.chat', 'openai.responses', 'good'),
  via('openai.images', 'openai.responses', 'good'),
  via('anthropic.messages', 'openai.responses'),
  via('gemini.generate', 'openai.responses')
]))
/** An OpenAI-like type: three exits, Anthropic and Gemini converted into chat. */
const openai = protocolColumns(type(['openai'], [
  ep('openai.chat', true),
  ep('openai.responses', true),
  ep('openai.images', true),
  via('anthropic.messages', 'openai.chat'),
  via('gemini.generate', 'openai.chat')
]))

const OPEN: ScopeState = { protocols: null, extra: [], rules: {} }
const sorted = (ids: readonly string[]) => [...ids].sort()
/** The fields with every list sorted: two states saying the same compare equal. */
const norm = (s: ScopeState) => ({
  protocols: s.protocols && sorted(s.protocols),
  extra: sorted(s.extra),
  rules: Object.fromEntries(Object.entries(s.rules).map(([m, ids]) => [m, sorted(ids)]))
})

/** The state a flow document stands for; throws on a problem. */
function stateOf(cols: ProtocolColumns, doc: FlowDoc, was: ScopeState = OPEN, models: string[] = []): ScopeState {
  const s = fromFlow(cols, doc, was, models)
  if (isFlowProblem(s)) throw new Error(`problem: ${JSON.stringify(s)}`)
  return s
}

/** The state after a trip through the JSON view's text. */
function roundTrip(cols: ProtocolColumns, s: ScopeState, models: string[] = []): ScopeState {
  const doc = parseFlow(flowText(toFlow(cols, s, models)))
  if (isFlowProblem(doc)) throw new Error(`problem: ${JSON.stringify(doc)}`)
  return stateOf(cols, doc, s, models)
}

describe('flow JSON: one exit (Codex)', () => {
  const all: ScopeState = { protocols: null, extra: ['openai.chat', 'openai.images', 'anthropic.messages', 'gemini.generate'], rules: {} }

  it('names the models of every entry converted into the exit', () => {
    expect(toFlow(codex, all, [])).toEqual({ 'openai.responses': { models: '*', from: { 'openai.chat': '*', 'openai.images': '*', 'anthropic.messages': '*', 'gemini.generate': '*' } } })
    expect(flowText(toFlow(codex, all, []))).toBe(
      '{\n  "openai.responses": {\n    "models": ["*"],\n    "from": {\n      "openai.chat": ["*"],\n      "openai.images": ["*"],\n      "anthropic.messages": ["*"],\n      "gemini.generate": ["*"]\n    }\n  }\n}'
    )
    expect(norm(roundTrip(codex, all))).toEqual(norm(all))
  })

  it('reads the design example back into the saved fields', () => {
    const doc = parseFlow('{"openai.responses": {"models": ["*"], "from": {"openai.chat": ["*"], "openai.images": ["*"], "anthropic.messages": ["*"], "gemini.generate": ["*"]}}}')
    expect(norm(stateOf(codex, doc as FlowDoc))).toEqual(norm(all))
    // ["*"] is every model, the exit's and an entry's alike.
    expect(parseFlow('{"openai.responses": {"models": ["*"], "from": {"openai.chat": ["*"]}}}')).toEqual({ 'openai.responses': { models: '*', from: { 'openai.chat': '*' } } })
  })

  it('leaves `from` out when nothing is converted into the exit', () => {
    expect(toFlow(codex, OPEN, ['gpt-5.6'])).toEqual({ 'openai.responses': { models: '*' } })
    expect(stateOf(codex, { 'openai.responses': { models: '*' } })).toEqual(OPEN)
  })

  it('names the models of an entry served for other models than its exit', () => {
    const s: ScopeState = { protocols: null, extra: [], rules: { 'claude-x': ['openai.responses', 'anthropic.messages'] } }
    const doc = toFlow(codex, s, ['gpt-5.6', 'claude-x'])
    expect(doc).toEqual({ 'openai.responses': { models: '*', from: { 'anthropic.messages': ['claude-x'] } } })
    expect(flowText(doc)).toContain('"from": {"anthropic.messages": ["claude-x"]}')
    expect(norm(roundTrip(codex, s, ['gpt-5.6', 'claude-x']))).toEqual(norm(s))
  })

  it('writes an entry the card gives only gpt-image-2 with its models, and reads the text back to the same fields', () => {
    const models = ['gpt-5.5', 'gpt-image-2']
    const images = codex.cross[1]
    const chat: ScopeState = { protocols: null, extra: ['openai.chat'], rules: {} }
    const s = withServedModels(codex, withScope(codex, chat, images, 'some'), images, ['gpt-image-2'], models)
    const text = flowText(toFlow(codex, s, models))
    expect(text).toBe('{\n  "openai.responses": {\n    "models": ["*"],\n    "from": {"openai.chat": ["*"], "openai.images": ["gpt-image-2"]}\n  }\n}')
    expect(norm(stateOf(codex, parseFlow(text) as FlowDoc, OPEN, models))).toEqual(norm(s))
    expect(norm(s)).toEqual({ protocols: null, extra: ['openai.chat'], rules: { 'gpt-image-2': ['openai.chat', 'openai.images', 'openai.responses'] } })
  })

  it('writes a closed exit an entry is still converted into without models, the entry with its own', () => {
    const s: ScopeState = { protocols: [], extra: ['openai.chat'], rules: {} }
    expect(toFlow(codex, s, [])).toEqual({ 'openai.responses': { from: { 'openai.chat': '*' } } })
    expect(flowText(toFlow(codex, s, []))).toBe('{\n  "openai.responses": {\n    "from": {"openai.chat": ["*"]}\n  }\n}')
    expect(norm(roundTrip(codex, s))).toEqual(norm(s))
    // Read from scratch too: the exit stays closed, the entry open.
    expect(norm(stateOf(codex, toFlow(codex, s, []), OPEN))).toEqual(norm(s))
  })

  it('keeps an entry of models that only have a rule when another entry is edited', () => {
    // x-only is no model of the account: chat serves the account's models, not it.
    const s: ScopeState = { protocols: null, extra: ['openai.chat'], rules: { 'x-only': ['openai.responses'] } }
    const doc = toFlow(codex, s, ['gpt-5.6'])
    expect(doc).toEqual({ 'openai.responses': { models: '*', from: { 'openai.chat': ['gpt-5.6'] } } })
    doc['openai.responses'].from!['anthropic.messages'] = '*'
    const edited = stateOf(codex, parseFlow(flowText(doc)) as FlowDoc, s, ['gpt-5.6'])
    expect(norm(edited)).toEqual({ protocols: null, extra: ['anthropic.messages', 'openai.chat'], rules: { 'x-only': ['anthropic.messages', 'openai.responses'] } })
  })
})

describe('flow JSON: several exits (OpenAI)', () => {
  it('writes one entry per open exit; an exit left out is closed', () => {
    const s: ScopeState = { protocols: ['openai.chat', 'openai.images'], extra: ['anthropic.messages'], rules: {} }
    expect(toFlow(openai, s, [])).toEqual({ 'openai.chat': { models: '*', from: { 'anthropic.messages': '*' } }, 'openai.images': { models: '*' } })
    expect(norm(roundTrip(openai, s))).toEqual(norm(s))
    expect(norm(stateOf(openai, { 'openai.responses': { models: '*' } }))).toEqual({ protocols: ['openai.responses'], extra: [], rules: {} })
    // Every exit open is saved as null; nothing written closes everything.
    expect(stateOf(openai, { 'openai.chat': { models: '*' }, 'openai.responses': { models: '*' }, 'openai.images': { models: '*' } }).protocols).toBeNull()
    expect(stateOf(openai, {})).toEqual({ protocols: [], extra: [], rules: {} })
  })

  it('writes an open exit serving none of the listed models as an empty list, and reads it back open', () => {
    const s: ScopeState = { protocols: null, extra: [], rules: { [REST]: ['openai.chat', 'openai.responses'] } }
    const doc = toFlow(openai, s, [])
    expect(doc).toEqual({ 'openai.chat': { models: '*' }, 'openai.responses': { models: '*' }, 'openai.images': { models: [] } })
    expect(norm(roundTrip(openai, s))).toEqual(norm(s))
    // Edited elsewhere, the exit stays open.
    const edited = stateOf(openai, { ...doc, 'openai.chat': { models: '*', from: { 'anthropic.messages': '*' } } }, s, [])
    expect(edited.protocols).toBeNull()
    expect(toFlow(openai, edited, [])['openai.images']).toEqual({ models: [] })
  })

  it('refuses to leave the only open exit serving chosen models', () => {
    const models = ['gpt-5.6', 'gpt-image-2']
    expect(fromFlow(openai, { 'openai.images': { models: ['gpt-image-2'] } }, OPEN, models)).toEqual({ problem: 'onlyExit' })
    expect(fromFlow(openai, { 'openai.chat': { models: '*' }, 'openai.images': { models: ['gpt-image-2'] } }, OPEN, models)).not.toHaveProperty('problem')
    expect(fromFlow(codex, { 'openai.responses': { models: [] } }, OPEN, models)).toEqual({ problem: 'onlyExit' })
    // Closing the other exits leaves it so too.
    const limited = stateOf(openai, { 'openai.chat': { models: '*' }, 'openai.images': { models: ['gpt-image-2'] } }, OPEN, models)
    expect(fromFlow(openai, { 'openai.images': { models: ['gpt-image-2'] } }, limited, models)).toEqual({ problem: 'onlyExit' })
    // Old data already so is kept, and its models can still be edited, as on the card.
    const old: ScopeState = { protocols: null, extra: [], rules: { 'gpt-5.6': ['openai.responses'], [REST]: ['openai.chat'] } }
    expect(toFlow(codex, old, models)).toEqual({ 'openai.responses': { models: ['gpt-5.6'], from: { 'openai.chat': ['gpt-image-2'] } } })
    const more: FlowDoc = { 'openai.responses': { models: ['gpt-5.6'], from: { 'openai.chat': ['gpt-image-2'], 'anthropic.messages': ['gpt-5.6'] } } }
    expect(norm(stateOf(codex, more, old, models)).rules).toEqual({ 'gpt-5.6': ['anthropic.messages', 'openai.responses'], [REST]: ['openai.chat'] })
    expect(fromFlow(codex, { 'openai.responses': { models: ['gpt-5.6', 'gpt-image-2'] } }, old, models)).not.toHaveProperty('problem')
  })

  it('gives an exit chosen models through a rule of the other models ("*")', () => {
    const doc: FlowDoc = { 'openai.chat': { models: '*' }, 'openai.responses': { models: '*' }, 'openai.images': { models: ['gpt-image-2'] } }
    const models = ['gpt-5.6', 'gpt-image-2']
    const s = stateOf(openai, doc, OPEN, models)
    expect(s.protocols).toBeNull()
    expect(norm(s).rules).toEqual({
      [REST]: ['openai.chat', 'openai.responses'],
      'gpt-image-2': ['openai.chat', 'openai.images', 'openai.responses']
    })
    expect(toFlow(openai, s, models)).toEqual(doc)
    expect(flowText(doc)).toContain('"openai.images": {\n    "models": ["gpt-image-2"]\n  }')
    expect(norm(roundTrip(openai, s, models))).toEqual(norm(s))
  })

  it('reads an entry of its exit\'s models as following it, and one of other models as its own', () => {
    const models = ['a', 'b']
    const s = stateOf(openai, { 'openai.chat': { models: ['a'], from: { 'anthropic.messages': ['a'], 'gemini.generate': ['b'] } }, 'openai.responses': { models: '*' } }, OPEN, models)
    expect(norm(s).rules).toEqual({ [REST]: ['openai.responses'], a: ['anthropic.messages', 'openai.chat', 'openai.responses'], b: ['gemini.generate', 'openai.responses'] })
    // An exit given other models leaves an entry whose models the text keeps as they were.
    const all: ScopeState = { protocols: null, extra: ['anthropic.messages'], rules: {} }
    const edited = stateOf(openai, { 'openai.chat': { models: ['a'], from: { 'anthropic.messages': '*' } }, 'openai.responses': { models: '*' }, 'openai.images': { models: '*' } }, all, models)
    expect(toFlow(openai, edited, models)['openai.chat']).toEqual({ models: ['a'], from: { 'anthropic.messages': '*' } })
  })

  it('lets an entry serve every model while its exit serves chosen ones', () => {
    const doc: FlowDoc = { 'openai.chat': { models: ['a'], from: { 'anthropic.messages': '*', 'gemini.generate': ['a'] } }, 'openai.responses': { models: '*' } }
    const s = stateOf(openai, doc, OPEN, ['a', 'b'])
    expect(toFlow(openai, s, ['a', 'b'])).toEqual(doc)
    expect(norm(roundTrip(openai, s, ['a', 'b']))).toEqual(norm(s))
  })
})

describe('flow JSON: ids no column shows', () => {
  it('keeps own protocols the type no longer declares, stale extra ones and unknown ones of a rule', () => {
    const s: ScopeState = { protocols: ['openai.responses', 'legacy.chat'], extra: ['openai.chat', 'acme.chat'], rules: { m1: ['openai.responses', 'openai.chat', 'gone.proto'] } }
    expect(toFlow(codex, s, ['m1'])).toEqual({ 'openai.responses': { models: '*', from: { 'openai.chat': '*' } } })
    expect(norm(roundTrip(codex, s, ['m1']))).toEqual(norm(s))
    // Through an edit of the flow too: the entry goes, the hidden ids stay.
    const edited = stateOf(codex, { 'openai.responses': { models: '*' } }, s, ['m1'])
    expect(norm(edited)).toEqual({ protocols: ['legacy.chat', 'openai.responses'], extra: ['acme.chat'], rules: { m1: ['gone.proto', 'openai.responses'] } })
  })

  it('lists an entry whose target is no exit under that target', () => {
    const odd = protocolColumns(type(['openai'], [ep('openai.responses', true), via('openai.chat', 'openai.gone')]))
    const s: ScopeState = { protocols: null, extra: ['openai.chat'], rules: {} }
    expect(toFlow(odd, s, [])).toEqual({ 'openai.responses': { models: '*' }, 'openai.gone': { models: '*', from: { 'openai.chat': '*' } } })
    expect(norm(roundTrip(odd, s))).toEqual(norm(s))
  })
})

describe('flow JSON: what it refuses', () => {
  it('says a text is no JSON, or not shaped as exits', () => {
    expect(parseFlow('{')).toEqual({ problem: 'json' })
    expect(parseFlow('  ')).toEqual({})
    for (const text of [
      '[]', 'null', '{"openai.chat": 1}', '{"openai.chat": {}}', '{"openai.chat": {"models": "all"}}',
      // Models are always a list: the bare "*" is gone, for the exit and its entries.
      '{"openai.chat": {"models": "*"}}', '{"openai.chat": {"models": ["*"], "from": {"anthropic.messages": "*"}}}',
      // A closed exit is written only for its entries.
      '{"openai.chat": {"from": {}}}',
      '{"openai.chat": {"models": [""]}}', '{"openai.chat": {"models": ["*"], "from": "anthropic.messages"}}',
      // The entries by key, each with its models: the list form is gone.
      '{"openai.chat": {"models": ["*"], "from": ["anthropic.messages"]}}',
      '{"openai.chat": {"models": ["*"], "from": [{"protocol": "anthropic.messages", "models": ["*"]}]}}',
      '{"openai.chat": {"models": ["*"], "from": {"anthropic.messages": 1}}}', '{"openai.chat": {"models": ["*"], "from": {"": ["*"]}}}',
      '{"openai.chat": {"models": ["*"], "from": {"anthropic.messages": {"models": ["*"]}}}}',
      '{"openai.chat": {"models": ["*"], "form": {"anthropic.messages": ["*"]}}}',
      // A model twice, "*" with model names or twice, and an entry of no models (leaving it out closes it).
      '{"openai.chat": {"models": ["a", "a"]}}', '{"openai.chat": {"models": ["*"], "from": {"anthropic.messages": ["a", "a"]}}}',
      '{"openai.chat": {"models": ["*", "a"]}}', '{"openai.chat": {"models": ["*", "*"]}}',
      '{"openai.chat": {"models": ["*"], "from": {"anthropic.messages": ["a", "*"]}}}',
      '{"openai.chat": {"models": ["*"], "from": {"anthropic.messages": []}}}'
    ]) expect(parseFlow(text), text).toEqual({ problem: 'shape' })
  })

  it('names a key or an entry it does not know', () => {
    const unknown = (doc: FlowDoc) => fromFlow(openai, doc, OPEN, [])
    expect(unknown({ 'openai.nope': { models: '*' } })).toEqual({ problem: 'unknown', protocol: 'openai.nope' })
    expect(unknown({ 'openai.chat': { models: '*', from: { 'acme.chat': '*' } } })).toEqual({ problem: 'unknown', protocol: 'acme.chat' })
    // An exit is no entry, and an entry belongs under the exit it is converted into.
    expect(unknown({ 'openai.chat': { models: '*', from: { 'openai.responses': '*' } } })).toEqual({ problem: 'unknown', protocol: 'openai.responses' })
    expect(unknown({ 'openai.responses': { models: '*', from: { 'anthropic.messages': '*' } } })).toEqual({ problem: 'unknown', protocol: 'anthropic.messages' })
  })
})

describe('flow JSON: text', () => {
  it('lays out the document and its exits, and keeps a short list or the entries on one line', () => {
    expect(flowText({})).toBe('{}')
    expect(flowText({ 'openai.chat': { models: ['a', 'b'], from: { 'anthropic.messages': ['a', 'b'], 'gemini.generate': '*' } } })).toBe(
      '{\n  "openai.chat": {\n    "models": ["a", "b"],\n    "from": {"anthropic.messages": ["a", "b"], "gemini.generate": ["*"]}\n  }\n}'
    )
  })

  it('puts entries that do not fit one a line', () => {
    const text = flowText({ 'openai.responses': { models: '*', from: { 'openai.chat': '*', 'openai.images': ['gpt-image-2'], 'anthropic.messages': '*', 'gemini.generate': ['gemini-3-pro'] } } })
    expect(text).toBe([
      '{', '  "openai.responses": {', '    "models": ["*"],', '    "from": {',
      '      "openai.chat": ["*"],', '      "openai.images": ["gpt-image-2"],', '      "anthropic.messages": ["*"],', '      "gemini.generate": ["gemini-3-pro"]',
      '    }', '  }', '}'
    ].join('\n'))
  })

  it('puts a list that does not fit one item a line', () => {
    const models = Array.from({ length: 8 }, (_, i) => `a-rather-long-model-name-${i}`)
    const text = flowText({ 'openai.chat': { models } })
    expect(text).toBe(`{\n  "openai.chat": {\n    "models": [\n${models.map(m => `      "${m}"`).join(',\n')}\n    ]\n  }\n}`)
    expect(parseFlow(text)).toEqual({ 'openai.chat': { models } })
  })

  it('counts the comma after a value in its line\'s width', () => {
    // `    "models": ["m…m"]` is 100 columns: it fits as the last field, not with a comma after it.
    const models = ['m'.repeat(82)]
    expect(flowText({ 'openai.chat': { models } }).split('\n')[2]).toHaveLength(100)
    const lines = flowText({ 'openai.chat': { models, from: { 'anthropic.messages': models } } }).split('\n')
    expect(lines.slice(2, 5)).toEqual(['    "models": [', `      "${models[0]}"`, '    ],'])
    expect(lines.every(l => l.length <= 100)).toBe(true)
  })

  it('escapes what JSON escapes', () => {
    const doc: FlowDoc = { 'openai.chat': { models: ['say "hi", ok: yes'] } }
    expect(parseFlow(flowText(doc))).toEqual(doc)
  })
})
