import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { HubApp, createHubRouter } from '@subhub/web-kit'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory } from 'vue-router'
import { getAuthToken, kit, setAuthSession, useCurrentUser } from '@/kit'
import AccountsView from '@/views/AccountsView.vue'
import SettingsView from '@/views/SettingsView.vue'

const json = (data: unknown) => new Response(JSON.stringify({ data }))

describe('grok console on web-kit', () => {
  afterEach(() => {
    kit.client.clearAuthSession()
    localStorage.clear()
    document.body.innerHTML = ''
  })

  it('names the Hub and the keys it issues', () => {
    expect(kit.brand).toEqual({ logoText: 'GH', hubName: 'Grok Hub', platform: 'Grok' })
    expect(kit.keyPrefixes).toEqual({ admin: 'gkh_adm_', account: 'gkh_ak_' })
  })

  // A changed key signs every administrator out and forgets their language, theme and refresh interval.
  it('keeps language, theme, refresh interval and session under its own storage keys', async () => {
    localStorage.setItem('gkh.locale', 'en')
    localStorage.setItem('gkh.theme', 'dark')
    localStorage.setItem('grok_hub_token', 's2h_stored')
    kit.preferences.initPreferences()
    expect([kit.preferences.locale.value, kit.preferences.theme.value]).toEqual(['en', 'dark'])
    expect(document.documentElement.classList.contains('dark')).toBe(true)
    expect(getAuthToken()).toBe('s2h_stored')

    const user = { id: 3, username: 'ops', role: 'viewer' }
    setAuthSession('s2h_new', user)
    kit.preferences.setLocale('zh')
    kit.preferences.setTheme('light')
    kit.autoRefresh.useAutoRefreshState().refreshIntervalSec.value = 30
    await flushPromises()
    expect(useCurrentUser().isViewer.value).toBe(true)
    expect({ ...localStorage }).toEqual({
      'gkh.locale': 'zh',
      'gkh.theme': 'light',
      grok_hub_auto_refresh: '30',
      grok_hub_token: 's2h_new',
      grok_hub_user: JSON.stringify(user)
    })
    kit.autoRefresh.useAutoRefreshState().refreshIntervalSec.value = 0
  })

  // Mounts the whole console, which takes seconds on a busy machine.
  it('serves its four pages', { timeout: 15_000 }, async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = String(input)
      if (url.endsWith('/admin/me')) return json({ id: 1, username: 'root', role: 'admin' })
      if (url.includes('/overview')) return json({ total_accounts: 4 })
      if (url.includes('/settings')) return json({ session_pool_size: 4, session_ttl_minutes: 240, proactive_refresh_enabled: true, request_compression_enabled: true, require_proxy: false, web_sso_enabled: false })
      if (url.includes('/api-keys')) return json([])
      return json({ items: [], total: 0 })
    })
    const router = createHubRouter({ kit, accountsView: AccountsView, settingsView: SettingsView, history: createMemoryHistory() })
    const wrapper = mount(HubApp, { global: { plugins: [ElementPlus, router] }, attachTo: document.body })
    await router.isReady()
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/login')
    expect(document.title).toBe('管理员登录 · Grok Hub')

    setAuthSession('s2h_live', { id: 1, username: 'root', role: 'admin' })
    await router.push('/accounts')
    await flushPromises()
    expect(wrapper.get('[data-testid="stat-total"]').text()).toContain('4')
    await router.push('/settings')
    await flushPromises()
    expect(wrapper.find('[data-testid="session-pool-size"]').exists()).toBe(true)
    await router.push('/api-keys')
    await flushPromises()
    expect(wrapper.text()).toContain('gkh_adm_...')
    expect(wrapper.text()).toContain('gkh_ak_...')
    expect(wrapper.findAll('.el-menu-item').map((item) => item.text())).toEqual([
      '账号状态大盘',
      '管理 API Key',
      '全局客户端与会话设置'
    ])
    wrapper.unmount()
  })
})
