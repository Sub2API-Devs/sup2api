import { normalizeModels, type TagType } from '@subhub/web-kit'
import type { GptAccount, NativeTestTransport } from '@/api/types'
import { t } from '@/kit'

export const DEFAULT_TEST_MODEL = 'gpt-6.3-astra'
export const DEFAULT_TEST_PROMPT = 'Reply with OK only.'

export const OFFICIAL_CHAT_MODELS = [
  'gpt-6.3-astra',
  'gpt-6.2-astra',
  'gpt-6.2-sol',
  'gpt-6.1-sol',
  'gpt-6.1-terra',
  'gpt-6-astra',
  'gpt-6-sol',
  'gpt-6-luna',
  'gpt-5.6-luna'
] as const

export const OFFICIAL_CODEX_MODELS = [
  ...OFFICIAL_CHAT_MODELS,
  'gpt-image-2'
] as const

export const FLAGSHIP_CODEX_MODELS = [
  'gpt-6.3-astra',
  'gpt-6.2-astra',
  'gpt-6.2-sol',
  'gpt-5.6-luna'
] as const

export type ModelPresetKey = 'primary' | 'flagship' | 'all_chat' | 'image'

export interface ModelPresetGroup {
  key: ModelPresetKey
  label: string
  models: readonly string[]
}

export function getModelPresetGroups(): ModelPresetGroup[] {
  return [
    {
      key: 'primary',
      label: t('modelTest.presetPrimary', { model: DEFAULT_TEST_MODEL }),
      models: [DEFAULT_TEST_MODEL]
    },
    {
      key: 'flagship',
      label: t('modelTest.presetFlagship'),
      models: FLAGSHIP_CODEX_MODELS
    },
    {
      key: 'all_chat',
      label: t('modelTest.presetAllChat', { count: OFFICIAL_CHAT_MODELS.length }),
      models: OFFICIAL_CHAT_MODELS
    },
    {
      key: 'image',
      label: t('modelTest.presetImage'),
      models: ['gpt-image-2']
    }
  ]
}

export function getNativeTransportOptions(): { value: NativeTestTransport; label: string }[] {
  return [
    { value: 'auto', label: t('modelTest.transportAuto') },
    { value: 'ws', label: t('modelTest.transportWs') },
    { value: 'http', label: t('modelTest.transportHttp') }
  ]
}

/** The accounts a batch test starts with. */
export const activeAccountIds = (accounts: readonly GptAccount[]): number[] =>
  accounts.filter((acc) => acc.status === 'active').map((acc) => acc.id)

export function matchesModelPreset(current: readonly string[], presetModels: readonly string[]): boolean {
  const normalized = normalizeModels(current)
  if (normalized.length !== presetModels.length) return false
  return presetModels.every((m) => normalized.includes(m))
}

export function formatTransportMeta(
  transport?: string | null
): { label: string; type: TagType } | null {
  const key = (transport ?? '').trim().toLowerCase()
  if (!key) return null
  if (key === 'ws' || key === 'websocket') {
    return { label: 'WS 101', type: 'primary' }
  }
  if (key === 'http' || key === 'sse' || key === 'http_sse') {
    return { label: 'HTTP SSE', type: 'info' }
  }
  if (key === 'images_http' || key === 'image_http' || key === 'images') {
    return { label: 'Images HTTP', type: 'warning' }
  }
  return { label: (transport ?? '').trim(), type: 'info' }
}
