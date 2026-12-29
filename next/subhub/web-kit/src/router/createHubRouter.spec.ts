import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { createMemoryHistory } from 'vue-router'
import HubApp from '../components/HubApp.vue'
import { kit } from '../testing/kit'
import { createHubRouter } from './createHubRouter'

const page = (text: string) => ({ template: `<p class="page">${text}</p>` })

async function mountConsole(path: string) {
  const router = createHubRouter({
    kit,
    accountsView: page('ACCOUNTS'),
    settingsView: page('SETTINGS'),
    extraRoutes: [{ path: 'usage', component: page('USAGE'), meta: { titleKey: 'overview.attentionSub' } }],
    history: createMemoryHistory()
  })
  const wrapper = mount(HubApp, { global: { plugins: [ElementPlus, kit, router] }, attachTo: document.body })
  await router.isReady() // the initial navigation of the history
  await router.push(path)
  await flushPromises()
  return { router, wrapper }
}

describe('createHubRouter with the real pages', () => {
  beforeEach(() => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (url) =>
      String(url).endsWith('/api/v1/admin/me')
        ? new Response(JSON.stringify({ data: { id: 1, username: 'root', role: 'admin' } }))
        : new Response(JSON.stringify({ data: [{ id: 3, name: 'ops', key_prefix: 'cxh_adm_1234', status: 'active' }] }))
    )
  })

  afterEach(() => {
    kit.client.clearAuthSession()
    document.body.innerHTML = ''
  })

  it('guards the pages and moves between them', async () => {
    const { router, wrapper } = await mountConsole('/settings')
    expect(router.currentRoute.value.path).toBe('/login')
    expect(document.title).toBe('管理员登录 · Codex Hub')
    expect(wrapper.get('.cxh-login-logo').text()).toBe('CH')

    kit.client.setAuthSession('s2h_x', { id: 1, username: 'root', role: 'admin' })
    await router.push('/')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/accounts')
    await router.push('/login')
    expect(router.currentRoute.value.path).toBe('/accounts')
    expect(wrapper.get('.page').text()).toBe('ACCOUNTS')
    expect(wrapper.findAll('.el-menu-item').map((item) => item.text())).toEqual(['账号状态大盘', '管理 API Key', '全局设置'])

    await router.push('/usage')
    await flushPromises()
    expect(wrapper.get('.page').text()).toBe('USAGE')
    await router.push('/nowhere')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/accounts')

    kit.preferences.setLocale('en')
    await flushPromises()
    expect(document.title).toBe('Accounts Dashboard · Codex Hub')
    wrapper.unmount()
  })

  it('shows the management keys with the prefixes of the Hub and returns to sign-in when the session ends', async () => {
    kit.client.setAuthSession('s2h_x', { id: 1, username: 'root', role: 'admin' })
    const { router, wrapper } = await mountConsole('/api-keys')
    const text = wrapper.text()
    expect(text).toContain('cxh_adm_...')
    expect(text).toContain('cxh_ak_...')
    expect(text).toContain('Codex 插件设置')
    expect(text).toContain('cxh_adm_1234••••')

    vi.mocked(fetch).mockResolvedValueOnce(new Response('{"error":{"code":"unauthorized","message":"x"}}', { status: 401 }))
    await expect(kit.client.apiRequest('/api/v1/accounts', { silent: true })).rejects.toThrow()
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/login')
    wrapper.unmount()
  })
})
