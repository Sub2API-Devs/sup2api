/// <reference types="vite/client" />
import { expect, it } from 'vitest'

const files = import.meta.glob<string>(['./*.ts', './*.vue', '!./words.spec.ts'], { query: '?raw', import: 'default', eager: true })

it('names no platform: what differs between them comes from the plugin', () => {
  const platform = /codex|grok|antigravity|openai|chatgpt|\bxai\b|google|gemini|cxh_|gkh_|agh_/i
  expect(Object.keys(files).length).toBeGreaterThan(20)
  expect(Object.keys(files).filter((path) => platform.test(files[path]))).toEqual([])
})
