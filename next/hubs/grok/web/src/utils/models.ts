import type { TestProtocol } from '@/api/types'

export const DEFAULT_TEST_MODEL = 'grok-4.6'
export const DEFAULT_TEST_PROMPT = 'Reply with OK only.'

/** Text models; image, video and voice models do not answer on the tested protocols. */
export const GROK_CHAT_MODELS: readonly string[] = [
  DEFAULT_TEST_MODEL,
  'grok-4.5',
  'grok-4.3',
  'grok-build-0.1',
  'grok-4.20-0309-reasoning',
  'grok-4.20-0309-non-reasoning'
]

export const TEST_PROTOCOLS: readonly { value: TestProtocol; label: string }[] = [
  { value: 'responses', label: 'Responses' },
  { value: 'chat', label: 'Chat Completions' }
]

export const formatProtocol = (protocol: string): string =>
  TEST_PROTOCOLS.find((p) => p.value === protocol)?.label ?? protocol

/** Trims model names and drops empty and repeated ones. */
export const normalizeModels = (models: readonly string[]): string[] =>
  [...new Set(models.map((m) => m.trim()).filter(Boolean))]
