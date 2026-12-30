import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { ApiKeysView, HubApp, LoginView, createHubRouter } from '@subhub/web-kit'
import { afterEach, describe, expect, it } from 'vitest'
import { createMemoryHistory } from 'vue-router'
import { getAuthToken, kit, setAuthSession, useCurrentUser } from '@/kit'
import { mockHub, settingsDto } from '@/testing/fixtures'
import AccountsView from '@/views/AccountsView.vue'
import SettingsView from '@/views/SettingsView.vue'

const admin = { id: 1, username: 'root', role: 'admin' }

async function openConsole() {
  const router = createHubRouter({ kit, accountsView: AccountsView, settingsView: SettingsView, history: createMemoryHistory() })
  const wrapper = mount(HubApp, { global: { plugins: [ElementPlus, router] }, attachTo: document.body })
  await router.isReady()
  await flushPromises()
  return { router, wrapper }
}

describe('antigravity console on web-kit', () => {
  afterEach(() => {
    kit.autoRefresh.useAutoRefreshState().refreshIntervalSec.value = 0
    kit.client.clearAuthSession()
    localStorage.clear()
    document.body.innerHTML = ''
    kit.preferences.initPreferences()
  })

  it('restores language, theme and session from the agreed storage keys', () => {
    localStorage.setItem('antigravity_hub_locale', 'en')
    localStorage.setItem('antigravity_hub_theme', 'dark')
    localStorage.setItem('antigravity_hub_token', 's2h_stored')
    kit.preferences.initPreferences()

    expect(kit.preferences.locale.value).toBe('en')
    expect(document.documentElement.lang).toBe('en')
    expect(document.documentElement.classList.contains('dark')).toBe(true)
    expect(getAuthToken()).toBe('s2h_stored')

    localStorage.setItem('antigravity_hub_locale', 'zh')
    localStorage.setItem('antigravity_hub_theme', 'light')
    kit.preferences.initPreferences()
    expect(document.documentElement.lang).toBe('zh-CN')
    expect(document.documentElement.classList.contains('dark')).toBe(false)
  })

  it('writes exactly the agreed storage keys', async () => {
    const user = { id: 3, username: 'ops', role: 'viewer' }
    setAuthSession('s2h_new', user)
    kit.preferences.setLocale('zh')
    kit.preferences.setTheme('dark')
    kit.autoRefresh.useAutoRefreshState().refreshIntervalSec.value = 30
    await flushPromises()
    expect(useCurrentUser().isViewer.value).toBe(true)
    expect({ ...localStorage }).toEqual({
      antigravity_hub_locale: 'zh',
      antigravity_hub_theme: 'dark',
      antigravity_hub_auto_refresh: '30',
      antigravity_hub_token: 's2h_new',
      antigravity_hub_user: JSON.stringify(user)
    })
  })

  it('guards and serves the four pages', async () => {
    mockHub({
      'GET /api/v1/admin/me': admin,
      'GET /api/v1/overview': {},
      'GET /api/v1/accounts': { items: [], total: 0 },
      'GET /api/v1/api-keys': { items: [] },
      'GET /api/v1/settings': settingsDto()
    })
    const { router, wrapper } = await openConsole()
    expect(router.currentRoute.value.path).toBe('/login')
    expect(wrapper.findComponent(LoginView).exists()).toBe(true)
    expect(document.title).toBe('管理员登录 · Antigravity Hub')

    setAuthSession('s2h_live', admin)
    for (const [path, view] of [['/accounts', AccountsView], ['/api-keys', ApiKeysView], ['/settings', SettingsView]] as const) {
      await router.push(path)
      await flushPromises()
      expect(wrapper.findComponent(view).exists(), path).toBe(true)
    }
    await router.push('/api-keys')
    await flushPromises()
    expect(wrapper.text()).toContain('agh_adm_...')
    expect(wrapper.text()).toContain('agh_ak_...')
    expect(wrapper.text()).toContain('Google AI / Antigravity')
  }, 15_000)

  it('switches language and theme from the page frame and keeps both after a reload', async () => {
    mockHub({
      'GET /api/v1/admin/me': admin,
      'GET /api/v1/overview': {},
      'GET /api/v1/accounts': { items: [], total: 0 }
    })
    setAuthSession('s2h_live', admin)
    kit.preferences.setTheme('light')
    const { wrapper } = await openConsole()
    expect(wrapper.text()).toContain('账号状态大盘')

    await wrapper.get('[data-testid="btn-toggle-locale"]').trigger('click')
    await wrapper.get('[data-testid="btn-toggle-theme"]').trigger('click')
    expect(wrapper.text()).toContain('Accounts Dashboard')
    expect(document.documentElement.classList.contains('dark')).toBe(true)

    document.documentElement.classList.remove('dark')
    kit.preferences.initPreferences()
    expect([kit.preferences.locale.value, kit.preferences.theme.value]).toEqual(['en', 'dark'])
    expect(document.documentElement.classList.contains('dark')).toBe(true)
  }, 15_000)
})
