import type { NativeTestTransport } from '@/api/types'
import type { ElTagType } from './format'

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
  'gpt-5.6-sol',
  'gpt-5.6-terra',
  'gpt-5.6-luna',
  'gpt-5.5',
  'gpt-5.4'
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

export const MODEL_PRESET_GROUPS: readonly ModelPresetGroup[] = [
  {
    key: 'primary',
    label: '主力模型 (gpt-6.3-astra)',
    models: [DEFAULT_TEST_MODEL]
  },
  {
    key: 'flagship',
    label: '核心旗舰组',
    models: FLAGSHIP_CODEX_MODELS
  },
  {
    key: 'all_chat',
    label: `全量对话模型 (${OFFICIAL_CHAT_MODELS.length})`,
    models: OFFICIAL_CHAT_MODELS
  },
  {
    key: 'image',
    label: '原生生图 (gpt-image-2)',
    models: ['gpt-image-2']
  }
] as const

export const NATIVE_TRANSPORT_OPTIONS: readonly { value: NativeTestTransport; label: string }[] = [
  { value: 'auto', label: '自动（对齐客户端默认：优先原生 WS）' },
  { value: 'ws', label: '原生 Responses WebSocket' },
  { value: 'http', label: '原生 HTTP SSE' }
] as const

export function normalizeModelSelection(models: readonly string[]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const raw of models) {
    const trimmed = typeof raw === 'string' ? raw.trim() : ''
    if (!trimmed || seen.has(trimmed)) continue
    seen.add(trimmed)
    out.push(trimmed)
  }
  return out
}

export function matchesModelPreset(current: readonly string[], presetModels: readonly string[]): boolean {
  const normalized = normalizeModelSelection(current)
  if (normalized.length !== presetModels.length) return false
  return presetModels.every((m) => normalized.includes(m))
}

export function formatTransportMeta(
  transport?: string | null
): { label: string; type: ElTagType } | null {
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
