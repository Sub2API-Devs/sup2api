// Fixtures of the protocol specs: the account types GET /account-types lists
// for an OpenAI API key, a Codex subscription and a Claude account, and a
// mount around the editor state. A type is written as its endpoints: the
// native ones are the protocols it declares, the others (local estimates
// aside) those a conversion serves.
import { defineComponent, type VNode } from 'vue'
import { mountPinned } from '@sub2api/ui/testing'
import type { Account, AccountType, AccountTypeEndpoint, ConversionGrade, ConverterProvider, SelectableProtocol } from '@/api/types'
import { i18n } from '@/i18n'
import { protocolSuggestion, suggestionSize } from '../createDefaults'
import { useProtocolEdit, type ProtocolEditor } from './useProtocolEdit'

export const ep = (protocol: string, native: boolean, grade: ConversionGrade = 'native', via?: string[]): AccountTypeEndpoint => ({
  method: 'POST',
  path: `/${protocol}`,
  protocol,
  platform: protocol.split('.')[0],
  native,
  grade,
  via
})

export const CORE: ConverterProvider = { provider: 'core', version: '', third_party: false }

/** A protocol a conversion serves, as selectable_protocols lists it; the core converts both sides unless `over` says otherwise. */
export const selectable = (protocol: string, target: string, grade: ConversionGrade = 'fair', over: Partial<SelectableProtocol> = {}): SelectableProtocol => ({
  protocol, label: { en: '' }, family: protocol.split('.')[0], target_protocol: target, grade, inbound: CORE, outbound: CORE, lossy_hints: [], suggested: false, ...over
})

export function type(platforms: string[], endpoints: AccountTypeEndpoint[], over: Partial<AccountType> = {}) {
  const suggested = over.suggested_protocols ?? []
  return {
    plugin_key: platforms[0], type: 'apikey', form: { mode: 'native', component: 'ApiKeyForm' }, default_models: [],
    platforms: platforms.map(id => ({ id, label: { en: id }, builtin: true, available: true })),
    endpoints,
    declared_protocols: endpoints.filter(e => e.native).map(e => ({ protocol: e.protocol, endpoint_id: e.protocol.split('.')[1], answer: 'passthrough' })),
    selectable_protocols: endpoints.filter(e => !e.native && e.grade !== 'local').map(e => selectable(e.protocol, e.via?.at(-1) ?? '', e.grade, { suggested: suggested.includes(e.protocol) })),
    suggested_protocols: suggested,
    ...over
  } as unknown as AccountType
}

/** An OpenAI API key type: four own protocols, Anthropic and Gemini through conversion, count_tokens estimated. */
export const openai = type(['openai'], [
  ep('openai.chat', true),
  ep('openai.responses', true),
  ep('openai.responses_ws', true),
  ep('openai.embeddings', true),
  ep('anthropic.count_tokens', false, 'local'),
  ep('anthropic.messages', false, 'fair', ['anthropic.messages', 'openai.chat']),
  ep('gemini.count_tokens', false, 'local'),
  ep('gemini.generate', false, 'fair', ['gemini.generate', 'openai.chat'])
])

/** A Codex type: it declares Responses only; Chat Completions is converted to it, and its plugin suggests opening it. */
export const codex = type(['openai'], [
  ep('openai.responses', true),
  ep('openai.chat', false, 'good', ['openai.chat', 'openai.responses']),
  ep('anthropic.messages', false, 'fair', ['anthropic.messages', 'openai.responses'])
], { suggested_protocols: ['openai.chat'] })

/** A Codex type that also converts OpenAI Images into Responses, as chatgpt-codex does. */
export const codexImages = type(['openai'], [
  ep('openai.responses', true),
  ep('openai.chat', false, 'good', ['openai.chat', 'openai.responses']),
  ep('openai.images', false, 'good', ['openai.images', 'openai.responses'])
], { suggested_protocols: ['openai.chat'] })

/** codexImages with the model rule its plugin suggests: gpt-image-2 on OpenAI Images only, as codex does. */
export const codexRules = { ...codexImages, suggested_model_protocols: [{ models: ['gpt-image-2'], protocols: ['openai.images'] }] } as AccountType

/** A Claude type. */
export const claude = type(['anthropic'], [
  ep('anthropic.messages', true),
  ep('anthropic.count_tokens', true),
  ep('openai.chat', false, 'fair', ['openai.chat', 'anthropic.messages']),
  ep('gemini.generate', false, 'fair', ['gemini.generate', 'anthropic.messages'])
])

/** An image type: one protocol on two endpoints, generations and edits. */
export const images = type(['openai'], [ep('openai.images', true), { ...ep('openai.images', true), path: '/openai.images/edits' }])

/** The saved protocol fields of an account; null for a new one. */
export type Saved = Pick<Account, 'protocols' | 'model_protocols' | 'extra_protocols'> | null

/**
 * Mounts what `render` draws around an editor state (useProtocolEdit) of an
 * account with `models`, loaded with `saved` (null: a new account, given
 * what its plugin suggests as the account editor fills it), on a wide
 * screen; returns the wrapper and the state.
 */
export function mountEditor(
  render: (editor: ProtocolEditor) => VNode,
  { accountType = openai, models = [], saved = null }: { accountType?: AccountType | null; models?: string[]; saved?: Saved } = {}
) {
  let editor!: ProtocolEditor
  const Host = defineComponent({
    setup() {
      editor = useProtocolEdit(() => accountType, () => models)
      editor.setSaved(saved)
      if (!saved) {
        const s = protocolSuggestion(accountType)
        editor.fill({ extra: s.extra, rules: s.rules }, suggestionSize(s))
      }
      return () => render(editor)
    }
  })
  const w = mountPinned(Host, { global: { plugins: [i18n] } }, { compact: false })
  return { w, editor }
}
