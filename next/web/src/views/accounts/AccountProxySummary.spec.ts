import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import type { Proxy } from '@/api/types'
import { i18n } from '@/i18n'

const { post, toast, copyText, state } = vi.hoisted(() => ({
  post: vi.fn(),
  toast: vi.fn(),
  copyText: vi.fn(),
  state: {
    proxy: null as Proxy | null,
    canManage: true
  }
}))

vi.mock('@sub2api/host', async (original) => ({ ...(await original<object>()), api: { post } }))
vi.mock('@sub2api/ui', async (original) => ({ ...(await original<typeof import('@sub2api/ui')>()), toast }))
vi.mock('@/composables/lookups', async () => {
  const { computed } = await import('vue')
  return { useProxyById: (id: () => number | null | undefined) => computed(() => (id() ? state.proxy : null)) }
})
vi.mock('@/composables/useScope', async (original) => ({
  ...(await original<typeof import('@/composables/useScope')>()),
  useScope: () => ({ can: () => state.canManage })
}))
vi.mock('@/utils/clipboard', () => ({ copyText: (text: string) => copyText(text) }))

import AccountProxySummary from './AccountProxySummary.vue'

describe('AccountProxySummary', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    i18n.global.locale.value = 'zh'
    state.canManage = true
    copyText.mockResolvedValue(true)
    state.proxy = {
      id: 176,
      name: 'http://proxy.example.com:10148',
      protocol: 'http',
      host: 'proxy.example.com',
      port: 10148,
      username: 'user_01',
      has_password: true,
      password_masked: 'pa****rd',
      status: 'active',
      real_ip: '203.0.113.30'
    }
  })

  it('shows masked proxy URL, exit IP, and supports reveal/hide and copy', async () => {
    post.mockResolvedValue({ url: 'http://user_01:password@proxy.example.com:10148' })
    const w = mount(AccountProxySummary, { props: { proxyId: 176 }, global: { plugins: [i18n] } })

    expect(w.get('[data-testid="proxy-display-url"]').text()).toBe('http://user_01:pa****rd@proxy.example.com:10148')
    expect(w.text()).toContain('203.0.113.30')

    // Reveal full URL
    await w.get('[data-testid="proxy-reveal-toggle"]').trigger('click')
    await flushPromises()
    expect(post).toHaveBeenCalledWith('/proxies/176/reveal-url')
    expect(w.get('[data-testid="proxy-display-url"]').text()).toBe('http://user_01:password@proxy.example.com:10148')
    expect(w.get('[data-testid="proxy-reveal-toggle"]').text()).toBe('隐藏')

    // Copy while already revealed reuses the revealed URL without another step-up call
    await w.get('[data-testid="proxy-copy-url"]').trigger('click')
    await flushPromises()
    expect(post).toHaveBeenCalledTimes(1)
    expect(copyText).toHaveBeenCalledWith('http://user_01:password@proxy.example.com:10148')

    // Hide restores masked URL
    await w.get('[data-testid="proxy-reveal-toggle"]').trigger('click')
    expect(w.get('[data-testid="proxy-display-url"]').text()).toBe('http://user_01:pa****rd@proxy.example.com:10148')
  })

  it('shows bare URL without reveal button when no password is stored and copies directly', async () => {
    state.proxy = {
      id: 177,
      name: 'http://proxy.example.com:10148',
      protocol: 'http',
      host: 'proxy.example.com',
      port: 10148,
      username: '',
      has_password: false,
      status: 'active'
    }
    state.canManage = false
    const w = mount(AccountProxySummary, { props: { proxyId: 177 }, global: { plugins: [i18n] } })

    expect(w.get('[data-testid="proxy-display-url"]').text()).toBe('http://proxy.example.com:10148')
    expect(w.find('[data-testid="proxy-reveal-toggle"]').exists()).toBe(false)

    await w.get('[data-testid="proxy-copy-url"]').trigger('click')
    await flushPromises()
    expect(post).not.toHaveBeenCalled()
    expect(copyText).toHaveBeenCalledWith('http://proxy.example.com:10148')
  })

  it('hides reveal and copy on password-protected proxy when caller lacks proxy:manage', () => {
    state.canManage = false
    const w = mount(AccountProxySummary, { props: { proxyId: 176 }, global: { plugins: [i18n] } })
    expect(w.get('[data-testid="proxy-display-url"]').text()).toBe('http://user_01:pa****rd@proxy.example.com:10148')
    expect(w.find('[data-testid="proxy-reveal-toggle"]').exists()).toBe(false)
    expect(w.find('[data-testid="proxy-copy-url"]').exists()).toBe(false)
  })
})
