import { describe, expect, it, vi } from 'vitest'
import { defineComponent, h } from 'vue'
import { mount } from '@vue/test-utils'
import { i18n } from '@/i18n'
import { learnProtocolLabels, useProtocolLabels } from './protocolLabels'
import type { ProtocolColumn } from './protocolBinding'

// The platform catalog is not served: the built-in one names the platforms.
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { get: vi.fn().mockRejectedValue(new Error('offline')) } }))

function labels() {
  let out!: ReturnType<typeof useProtocolLabels>
  mount(defineComponent({ setup: () => ((out = useProtocolLabels()), () => h('i')) }), { global: { plugins: [i18n] } })
  return out
}

describe('useProtocolLabels', () => {
  it("names a protocol with the server's label, then the console's name, then its id", () => {
    const { protocolName } = labels()
    expect(protocolName('openai.chat')).toBe(i18n.global.t('accounts.protocols.names.openai.chat'))
    expect(protocolName('acme.chat')).toBe('acme.chat')
    expect(protocolName('acme.chat', { en: 'Acme Chat', zh: 'Acme 对话' })).toBe(i18n.global.locale.value === 'zh' ? 'Acme 对话' : 'Acme Chat')
    expect(protocolName('openai.chat', 'Chat (server)')).toBe('Chat (server)')
  })

  it('remembers the labels a response carried for callers holding only ids', () => {
    const { protocolName, columnName } = labels()
    const column = { key: 'zed.talk', ids: ['zed.talk'], platform: 'zed', via: 'converted' } as ProtocolColumn
    expect(columnName(column)).toBe('zed zed.talk')
    learnProtocolLabels([{ protocol: 'zed.talk', label: 'Zed Talk' }, { protocol: 'zed.none', label: null }])
    expect(protocolName('zed.talk')).toBe('Zed Talk')
    // The server's label names the platform already.
    expect(columnName(column)).toBe('Zed Talk')
    expect(protocolName('zed.none')).toBe('zed.none')
    learnProtocolLabels(undefined)
  })
})
