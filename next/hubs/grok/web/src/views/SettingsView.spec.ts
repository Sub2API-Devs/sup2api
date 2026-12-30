import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElMessage } from 'element-plus'
import { apiRequest, setAuthSession } from '@/kit'
import SettingsView from './SettingsView.vue'

vi.mock('@/kit', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/kit')>()),
  apiRequest: vi.fn()
}))
enableAutoUnmount(afterEach)

const request = vi.mocked(apiRequest)
const remote = {
  client_version: '1.0.45',
  configured_client_version: '',
  client_identifier: 'grok-shell',
  configured_client_identifier: '',
  user_agent: 'grok-shell/1.0.45 (linux; aarch64)',
  configured_user_agent: '',
  fallback_user_agent: 'grok-shell/1.0.45 (linux; aarch64)',
  default_base_url: 'https://us-east-1.api.x.ai/v1',
  session_pool_size: 9,
  session_ttl_minutes: 60,
  proactive_refresh_enabled: false,
  request_compression_enabled: false,
  require_proxy: true,
  web_sso_enabled: true
}
const savedBody = {
  client_version: '',
  client_identifier: '',
  user_agent: '',
  default_base_url: 'https://us-east-1.api.x.ai/v1',
  session_pool_size: 9,
  session_ttl_minutes: 60,
  proactive_refresh_enabled: false,
  request_compression_enabled: false,
  require_proxy: true,
  web_sso_enabled: true
}

function mountView() {
  const wrapper = mount(SettingsView, { global: { plugins: [ElementPlus] } })
  const byId = (id: string) => wrapper.get(`[data-testid="${id}"]`)
  const locked = () => ['btn-restore-defaults', 'btn-save-settings'].map((id) => byId(id).attributes('disabled') !== undefined)
  const click = async (id: string) => {
    await byId(id).trigger('click')
    await flushPromises()
  }
  const puts = () => request.mock.calls.filter(([, options]) => options?.method === 'PUT').map(([, options]) => options?.body)
  return { wrapper, locked, click, puts }
}

describe('SettingsView', () => {
  beforeEach(() => {
    setAuthSession('s2h', { id: 1, username: 'root', role: 'admin' })
    request.mockReset().mockResolvedValue(remote)
    for (const kind of ['success', 'info'] as const) vi.spyOn(ElMessage, kind).mockReturnValue(undefined as never)
  })

  it.each([
    ['fails', () => Promise.reject(new Error('down'))],
    ['returns something else', () => Promise.resolve({})]
  ])('cannot overwrite the remote settings when loading %s, and recovers', async (_name, answer) => {
    request.mockImplementationOnce(answer)
    const { wrapper, locked, click, puts } = mountView()
    expect(locked()).toEqual([true, true])
    await flushPromises()
    expect(locked()).toEqual([true, true])
    expect(wrapper.find('form').exists()).toBe(false)
    await click('btn-save-settings')
    expect(puts()).toEqual([])

    await click('btn-reload-settings')
    expect(locked()).toEqual([false, false])
    await click('btn-save-settings')
    expect(puts()).toEqual([savedBody])
  })

  it('shows the identity in effect while none is configured', async () => {
    const { wrapper } = mountView()
    await flushPromises()
    expect(wrapper.get('[data-testid="identity-preview"]').text()).toContain('grok-shell/1.0.45 (linux; aarch64)')
  })

  it('saves a chosen platform', async () => {
    const { wrapper, click, puts } = mountView()
    await flushPromises()
    await wrapper.findAll('.cxh-identity-presets input')[3].setValue(true)
    await click('btn-save-settings')
    expect(puts()).toEqual([
      { ...savedBody, client_version: '1.0.45', client_identifier: 'grok-shell', user_agent: 'grok-shell/1.0.45 (macos; aarch64)' }
    ])
  })

  it('restores the defaults only once they are saved', async () => {
    const { click, puts } = mountView()
    await flushPromises()
    await click('btn-restore-defaults')
    expect(puts()).toEqual([])
    await click('btn-save-settings')
    expect(puts()).toEqual([
      {
        client_version: '',
        client_identifier: '',
        user_agent: '',
        default_base_url: 'https://cli-chat-proxy.grok.com/v1',
        session_pool_size: 4,
        session_ttl_minutes: 240,
        proactive_refresh_enabled: true,
        request_compression_enabled: true,
        require_proxy: false,
        web_sso_enabled: false
      }
    ])
  })

  it('turns the proxy requirement and web SSO on and off', async () => {
    const { wrapper, click, puts } = mountView()
    await flushPromises()
    for (const id of ['require-proxy', 'web-sso']) {
      const el = wrapper.get(`[data-testid="${id}"]`)
      await (el.element.tagName === 'INPUT' ? el : el.get('input')).setValue(false)
    }
    await click('btn-save-settings')
    expect(puts()).toEqual([{ ...savedBody, require_proxy: false, web_sso_enabled: false }])
  })

  it('is read-only for a viewer', async () => {
    setAuthSession('s2h', { id: 2, username: 'ro', role: 'viewer' })
    const { locked } = mountView()
    await flushPromises()
    expect(locked()).toEqual([true, true])
  })
})
