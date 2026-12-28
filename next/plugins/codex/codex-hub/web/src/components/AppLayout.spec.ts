import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, shallowMount } from '@vue/test-utils'
import { USER_STORAGE_KEY, clearAuthSession, setAuthSession, useCurrentUser } from '@/api/client'
import { fetchAdminMe } from '@/api/hub'
import type { AdminUser } from '@/api/types'
import AppLayout from './AppLayout.vue'

vi.mock('vue-router', () => ({
  useRoute: () => ({ path: '/accounts', meta: {} }),
  useRouter: () => ({ replace: vi.fn() })
}))
vi.mock('@/api/hub', () => ({ adminLogout: vi.fn(), fetchAdminMe: vi.fn() }))

const mountLayout = () =>
  shallowMount(AppLayout, { global: { renderStubDefaultSlot: false, stubs: { 'router-view': true } } })

describe('AppLayout', () => {
  afterEach(() => {
    clearAuthSession()
  })

  it('stores the refreshed user, but not after signing out meanwhile', async () => {
    const answers: ((user: AdminUser) => void)[] = []
    vi.mocked(fetchAdminMe).mockImplementation(() => new Promise((resolve) => answers.push(resolve)))
    const user = { id: 1, username: 'fresh', role: 'admin' }

    setAuthSession('s2h_live', { id: 1, username: 'cached', role: 'admin' })
    mountLayout()
    answers[0](user)
    await flushPromises()
    expect(useCurrentUser().currentUser.value?.username).toBe('fresh')

    mountLayout()
    clearAuthSession()
    answers[1](user)
    await flushPromises()
    expect(useCurrentUser().currentUser.value).toBeNull()
    expect(localStorage.getItem(USER_STORAGE_KEY)).toBeNull()
  })
})
