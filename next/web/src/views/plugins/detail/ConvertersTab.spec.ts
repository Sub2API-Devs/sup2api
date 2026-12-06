import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { i18n } from '@/i18n'
import type { PluginDetail } from '../pluginUtil'
import ConvertersTab from './ConvertersTab.vue'

// GET /plugins names the plugins: owners and providers show by name, not by key.
const api = vi.hoisted(() => ({ get: vi.fn(async () => []), list: vi.fn(async () => ({ items: [{ key: '_acme__codec', name: { en: 'Codec', zh: 'Codec' } }] })) }))
vi.mock('@sub2api/host', async (original) => ({ ...(await original<object>()), api }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ has: () => true }) }))
vi.mock('vue-router', () => ({ RouterLink: { props: ['to'], template: '<a :data-to="JSON.stringify(to)"><slot /></a>' } }))
enableAutoUnmount(afterEach)

const DETAIL = {
  key: '_acme__codec',
  display_id: 'acme/codec',
  name: 'Codec',
  status: 'enabled',
  converters: [
    { protocol: 'acme.lines', side: 'inbound', state: 'owner', reason: '', owner: '_acme__codec', active_provider: '_acme__codec' },
    { protocol: 'openai.chat', side: 'inbound', state: 'replaced', reason: '', owner: 'core', active_provider: '_acme__codec' },
    { protocol: 'anthropic.messages', side: 'inbound', state: 'inactive', reason: 'owner_kept', owner: 'core', active_provider: 'core' },
    { protocol: 'openai.responses', side: 'outbound', state: 'inactive', reason: 'outbound_not_replaceable', owner: 'core', active_provider: '' },
    { protocol: 'acme.talk', side: 'inbound', state: 'inactive', reason: 'brand_new_code', owner: 'other', active_provider: 'other' }
  ]
} as unknown as PluginDetail

const render = () => mount(ConvertersTab, { props: { detail: DETAIL }, global: { plugins: [i18n] } })
const cells = (w: ReturnType<typeof render>, protocol: string) =>
  w
    .findAll('tbody tr')
    .find((r) => r.text().includes(protocol))!
    .findAll('td')
    .map((c) => c.text())

describe('plugin converters tab', () => {
  it('lists each converter with its side, state, reason, owner and the provider in force', async () => {
    i18n.global.locale.value = 'zh'
    const w = render()
    await flushPromises()
    expect(cells(w, 'acme.lines').slice(1)).toEqual(['入站', '生效中', '—', 'Codec', 'Codec'])
    expect(cells(w, 'openai.chat').slice(1)).toEqual(['入站', '生效中（已替换 核心 的）', '—', '核心', 'Codec'])
    expect(cells(w, 'anthropic.messages').slice(1)).toEqual(['入站', '未生效', '安装时选择了保留现有转换器', '核心', '内置'])
    expect(cells(w, 'openai.responses').slice(1)).toEqual(['出站', '未生效', '出站侧只由所有者提供，不能替换', '核心', '无'])
    // A reason the console does not know is shown as its code.
    expect(cells(w, 'acme.talk')[3]).toBe('brand_new_code')
  })

  it('names a protocol and links it to the protocols page, where a side is switched', () => {
    i18n.global.locale.value = 'zh'
    const w = render()
    const link = w.findAll('tbody a').find((a) => a.text() === 'Chat Completions')!
    expect(JSON.parse(link.attributes('data-to')!)).toEqual({ path: '/protocols', query: { protocol: 'openai.chat' } })
    expect(JSON.parse(w.get('[data-testid="converters-manage"]').attributes('data-to')!)).toBe('/protocols')
    // Read only: nothing here switches a provider.
    expect(w.findAll('input, select').length).toBe(0)
  })
})
