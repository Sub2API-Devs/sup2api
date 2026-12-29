import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { HubApp, createHubRouter } from '@subhub/web-kit'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createMemoryHistory } from 'vue-router'
import { getAuthToken, kit, setAuthSession, useCurrentUser } from '@/kit'
import AccountsView from '@/views/AccountsView.vue'
import SettingsView from '@/views/SettingsView.vue'

const json = (data: unknown) => new Response(JSON.stringify({ data }))

describe('codex console on web-kit', () => {
  afterEach(() => {
    kit.client.clearAuthSession()
    localStorage.clear()
    document.body.innerHTML = ''
  })

  // A changed key signs every administrator out and forgets their language, theme and refresh interval.
  it('reads and writes the browser storage of the deployed console', async () => {
    localStorage.setItem('cxh.locale', 'en')
    localStorage.setItem('cxh.theme', 'dark')
    localStorage.setItem('codex_hub_token', 's2h_deployed')
    kit.preferences.initPreferences()
    expect([kit.preferences.locale.value, kit.preferences.theme.value]).toEqual(['en', 'dark'])
    expect(getAuthToken()).toBe('s2h_deployed')

    const user = { id: 3, username: 'ops', role: 'viewer' }
    setAuthSession('s2h_new', user)
    kit.preferences.setLocale('zh')
    kit.preferences.setTheme('light')
    kit.autoRefresh.useAutoRefreshState().refreshIntervalSec.value = 30
    await flushPromises()
    expect(useCurrentUser().isViewer.value).toBe(true)
    expect({ ...localStorage }).toEqual({
      'cxh.locale': 'zh',
      'cxh.theme': 'light',
      codex_hub_auto_refresh: '30',
      codex_hub_token: 's2h_new',
      codex_hub_user: JSON.stringify(user)
    })
    kit.autoRefresh.useAutoRefreshState().refreshIntervalSec.value = 0
  })

  it('serves the Codex pages in the shared frame', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = String(input)
      if (url.endsWith('/admin/me')) return json({ id: 1, username: 'root', role: 'admin' })
      if (url.includes('/overview')) return json({ total_accounts: 4 })
      if (url.includes('/settings')) return json({ telemetry_enabled: true })
      if (url.includes('/api-keys')) return json([])
      return json({ items: [], total: 0 })
    })
    const router = createHubRouter({
      kit,
      accountsView: AccountsView,
      settingsView: SettingsView,
      history: createMemoryHistory()
    })
    const wrapper = mount(HubApp, { global: { plugins: [ElementPlus, router] }, attachTo: document.body })
    await router.isReady()
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/login')
    expect(document.title).toBe('管理员登录 · Codex Hub · 单客户端会话中心')
    expect(wrapper.text()).toContain('统一会话链路 · 账号独立代理 · 双层密钥隔离')

    setAuthSession('s2h_live', { id: 1, username: 'root', role: 'admin' })
    for (const [path, view] of [['/accounts', AccountsView], ['/settings', SettingsView]] as const) {
      await router.push(path)
      await flushPromises()
      expect(wrapper.findComponent(view).exists(), path).toBe(true)
    }
    await router.push('/api-keys')
    await flushPromises()
    expect(wrapper.text()).toContain('cxh_adm_...')
    expect(wrapper.text()).toContain('cxh_ak_...')
    expect(wrapper.findAll('.el-menu-item').map((item) => item.text())).toEqual([
      '账号状态大盘',
      '管理 API Key',
      '全局客户端与会话设置'
    ])
    wrapper.unmount()
  }, 15_000)
})
