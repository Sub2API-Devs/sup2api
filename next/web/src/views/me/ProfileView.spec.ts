import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { reactive } from 'vue'
import { i18n } from '@/i18n'
import type { Me } from '@/api/types'
import ProfileView from './ProfileView.vue'

const mocks = vi.hoisted(() => ({ get: vi.fn(), put: vi.fn(), notify: vi.fn(), auth: {} as { me: object | null } }))
vi.mock('@sub2api/host', async (original) => ({ ...(await original<object>()), api: { get: mocks.get, put: mocks.put } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => mocks.auth }))
vi.mock('@/utils/errors', async (original) => ({ ...(await original<object>()), notifyError: mocks.notify }))
enableAutoUnmount(afterEach)

const me = (m: Partial<Me> = {}) => ({ id: 2, email: 'amy@x', display_name: 'Amy', roles: ['user'], permissions: [], superuser: false, ...m })
const stubs = { TwoFactorCard: true, PasskeysCard: true, SessionsCard: true, AccessKeysCard: true, ChangePasswordDialog: true }

async function render() {
  const w = mount(ProfileView, { global: { plugins: [i18n], stubs } })
  await flushPromises()
  const card = w.get('[data-testid="profile-rate-limits"]')
  return { w, card, caps: () => card.findAll('dd').map((d) => d.text()), pills: () => card.findAll('[data-limit]').map((p) => p.text()) }
}

beforeEach(() => {
  i18n.global.locale.value = 'zh'
  mocks.auth = reactive({ me: me() })
  mocks.get.mockReset().mockResolvedValue(me())
  mocks.put.mockReset()
  mocks.notify.mockReset()
})

describe('account rate limits on the profile', () => {
  it('shows the caps an administrator set and the use against them, read-only, as /me has them now', async () => {
    mocks.get.mockResolvedValue(me({ rpm_limit: 60, tpm_limit: 200_000, max_concurrency: 0, live: { rpm: 48, tpm: 1000, concurrency: 2 } }))
    const { card, caps, pills } = await render()
    expect(mocks.get).toHaveBeenCalledWith('/me')
    expect(card.findAll('dt').map((d) => d.text())).toEqual(['最大并发', '每分钟请求 (RPM)', '每分钟 Token (TPM)'])
    expect(caps()).toEqual(['不限', '60', '200,000'])
    expect(pills()).toEqual(['2', '48/60', '1K/200K'])
    expect(card.text()).toContain('由管理员配置，对您名下所有 API Key 汇总生效')
    expect(card.find('input, button').exists()).toBe(false)
  })

  it('reads unlimited without caps, the pills only with a live use', async () => {
    const { caps, pills } = await render()
    expect(caps()).toEqual(['不限', '不限', '不限'])
    expect(pills()).toEqual([])
    mocks.auth.me = me({ live: { rpm: 3, tpm: 0, concurrency: 1 } })
    await flushPromises()
    expect(pills()).toEqual(['1', '3', '0'])
  })

  it('keeps what it shows, silently, when /me fails', async () => {
    mocks.auth.me = me({ rpm_limit: 60 })
    mocks.get.mockRejectedValue(new Error('down'))
    const { caps } = await render()
    expect(caps()).toEqual(['不限', '60', '不限'])
    expect(mocks.notify).not.toHaveBeenCalled()
  })

  it('drops an answer overtaken by a saved profile', async () => {
    let answer = (_: unknown) => {}
    mocks.get.mockImplementation(() => new Promise((done) => (answer = done)))
    mocks.put.mockResolvedValue(me({ display_name: 'Ann' }))
    const { w } = await render()
    await w.get('[data-testid="profile-name"]').setValue('Ann')
    await w.get('[data-testid="profile-basics"] form').trigger('submit')
    await flushPromises()
    answer(me())
    await flushPromises()
    expect(mocks.auth.me).toMatchObject({ display_name: 'Ann' })
  })
})
