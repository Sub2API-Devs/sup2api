// The account-wide rate caps on the users page: the edit dialog's fields, the
// live column and the 10 s refresh.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ApiError } from '@sub2api/host'
import { SAutoRefresh } from '@sub2api/ui'
import { i18n } from '@/i18n'
import type { User } from '@/api/types'

const mocks = vi.hoisted(() => ({ users: [] as object[], detail: null as object | null, list: vi.fn(), get: vi.fn(), patch: vi.fn() }))
vi.mock('@sub2api/host', async (original) => {
  const real = await original<typeof import('@sub2api/host')>()
  return { ...real, api: { ...real.api, get: mocks.get, list: mocks.list, patch: mocks.patch } }
})
vi.mock('@/composables/lookups', async (original) => ({ ...(await original<object>()), fetchFirstPage: async () => [] }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ has: () => true, hasAction: () => true, me: { id: 1, superuser: true }, permissionsEpoch: 0 }) }))
vi.mock('vue-router', () => ({ useRoute: () => ({ query: {} }), useRouter: () => ({ push: vi.fn() }) }))
enableAutoUnmount(afterEach)

import UsersView from './UsersView.vue'

const SDropdown = { props: ['actions'], emits: ['select'], template: '<div class="row-actions"><button v-for="a in actions.filter(x => !x.hidden)" :key="a.key" :data-action="a.key" @click="$emit(\'select\', a.key)">{{ a.key }}</button></div>' }
const SFormModal = { props: ['open'], emits: ['submit'], template: '<form v-if="open" data-testid="modal" @submit.prevent="$emit(\'submit\')"><slot /></form>' }
const stubs = { SDropdown, SFormModal, EntityPicker: true, Teleport: true, UserCreateDialog: true, UserPricingDrawer: true, UserSegmentMoveDialog: true, AdjustBalanceModal: true, ResetPasswordDialog: true, TransferSuperAdminDialog: true }
const user = (u: Partial<User> = {}) => ({ id: 6, email: 'u6@x', display_name: '', roles: ['user'], status: 'active', ...u })

async function render() {
  const w = mount(UsersView, { global: { plugins: [i18n], stubs, directives: { permission: {} } } })
  await flushPromises()
  return w
}
async function edit(w: VueWrapper) {
  await w.get('tbody [data-action="edit"]').trigger('click')
  await flushPromises()
}
async function save(w: VueWrapper) {
  await w.get('[data-testid="modal"]').trigger('submit')
  await flushPromises()
}
const field = (w: VueWrapper, name: string) => w.get<HTMLInputElement>(`input[data-testid="user-limit-${name}"]`)
const values = (w: VueWrapper) => ['rpm_limit', 'tpm_limit', 'max_concurrency'].map((f) => field(w, f).element.value)
const closed = (w: VueWrapper) => ['rpm_limit', 'tpm_limit', 'max_concurrency'].map((f) => field(w, f).element.disabled)
/** The caps in the body of the last PATCH as sent: undefined members are not. */
const sentCaps = () => {
  const { rpm_limit, tpm_limit, max_concurrency } = mocks.patch.mock.calls.at(-1)![1]
  return JSON.parse(JSON.stringify({ rpm_limit, tpm_limit, max_concurrency }))
}
const pills = (w: VueWrapper) => w.findAll('[data-limit]').map((p) => p.text())

beforeEach(() => {
  localStorage.clear()
  i18n.global.locale.value = 'zh'
  mocks.users = [user({ rpm_limit: 60, tpm_limit: 0, max_concurrency: 4, live: { rpm: 48, tpm: 900, concurrency: 1 } })]
  mocks.detail = user({ rpm_limit: 60, tpm_limit: 0, max_concurrency: 4 })
  mocks.list.mockReset().mockImplementation(async () => ({ items: mocks.users, page: { page: 1, page_size: 20, total: mocks.users.length }, paged: true }))
  mocks.get.mockReset().mockImplementation(async (path: string) => (path.startsWith('/users/') ? mocks.detail : []))
  mocks.patch.mockReset().mockResolvedValue({})
})

describe('editing the rate caps of a user', () => {
  it('starts from the detail, an unlimited cap empty, and sends only the caps changed, a cleared one as 0', async () => {
    const w = await render()
    await edit(w)
    expect(values(w)).toEqual(['60', '', '4'])
    expect(field(w, 'tpm_limit').attributes('placeholder')).toBe('不限')
    await field(w, 'rpm_limit').setValue('')
    await save(w)
    expect(sentCaps()).toEqual({ rpm_limit: 0 })
    expect(w.find('[data-testid="modal"]').exists()).toBe(false)
    await edit(w)
    await field(w, 'tpm_limit').setValue('200000')
    await field(w, 'max_concurrency').setValue('4')
    await save(w)
    expect(sentCaps()).toEqual({ tpm_limit: 200000 })
  })

  it('sends no cap when only the name changed', async () => {
    const w = await render()
    await edit(w)
    await w.get('[data-testid="modal"] input').setValue('New name')
    await save(w)
    expect(mocks.patch).toHaveBeenCalledWith('/users/6', expect.objectContaining({ display_name: 'New name' }))
    expect(sentCaps()).toEqual({})
  })

  it('keeps the caps closed and unsent until the detail is read, whose values win over the row', async () => {
    let answer = (_: unknown) => {}
    mocks.get.mockImplementation((path: string) => (path === '/users/6' ? new Promise((done) => (answer = done)) : Promise.resolve([])))
    const w = await render()
    await edit(w)
    expect(closed(w)).toEqual([true, true, true])
    await save(w)
    expect(sentCaps()).toEqual({})
    await edit(w)
    answer({ id: 6, rpm_limit: 70, tpm_limit: 5000, max_concurrency: 0 })
    await flushPromises()
    expect(closed(w)).toEqual([false, false, false])
    expect(values(w)).toEqual(['70', '5000', ''])
    await save(w)
    expect(sentCaps()).toEqual({})
  })

  it('sends no cap when the detail cannot be read', async () => {
    mocks.get.mockImplementation(async (path: string) => {
      if (path === '/users/6') throw new ApiError(503, { code: 'unavailable', message: 'down' })
      return []
    })
    const w = await render()
    await edit(w)
    expect(closed(w)).toEqual([true, true, true])
    await save(w)
    expect(mocks.patch).toHaveBeenCalledTimes(1)
    expect(sentCaps()).toEqual({})
  })

  it('drops the answer to an earlier opening of the dialog', async () => {
    const answers: ((d: unknown) => void)[] = []
    mocks.get.mockImplementation((path: string) => (path === '/users/6' ? new Promise((done) => answers.push(done)) : Promise.resolve([])))
    const w = await render()
    await edit(w)
    w.getComponent(SFormModal).vm.$emit('update:open', false)
    await flushPromises()
    await edit(w)
    answers[1]({ id: 6, rpm_limit: 70, tpm_limit: 0, max_concurrency: 0 })
    await flushPromises()
    await field(w, 'rpm_limit').setValue('90')
    answers[0]({ id: 6, rpm_limit: 60, tpm_limit: 0, max_concurrency: 4 })
    await flushPromises()
    expect(values(w)).toEqual(['90', '', ''])
  })

  it('refuses a value out of range without a request, and shows the server\'s own field error', async () => {
    const w = await render()
    await edit(w)
    await field(w, 'max_concurrency').setValue('100001')
    await save(w)
    expect(mocks.patch).not.toHaveBeenCalled()
    expect(w.get('[data-testid="user-limits-fields"]').text()).toContain('请输入 0 到 100,000 之间的整数，或留空')
    mocks.patch.mockRejectedValueOnce(new ApiError(400, { code: 'invalid_argument', message: 'bad', details: { fields: [{ field: 'tpm_limit', code: 'invalid', message: 'tpm refused' }] } }))
    await field(w, 'max_concurrency').setValue('10')
    await save(w)
    expect(w.get('[data-testid="user-limits-fields"]').text()).toContain('tpm refused')
    expect(w.find('[data-testid="modal"]').exists()).toBe(true)
  })
})

describe('the live limits column', () => {
  it('shows every user\'s figures; last login and creation are hidden until chosen', async () => {
    const w = await render()
    expect(pills(w)).toEqual(['1/4', '48/60', '900'])
    const heads = w.findAll('th').map((h) => h.text())
    expect(heads).toContain('并发 / RPM / TPM')
    expect(heads).not.toContain('最近登录')
    expect(heads).not.toContain('创建时间')
  })
})

describe('users refresh', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => vi.useRealTimers())
  const pass = async (ms: number) => {
    await vi.advanceTimersByTimeAsync(ms)
    await flushPromises()
  }

  it('reloads the live figures every 10 s without dimming the rows', async () => {
    const w = await render()
    expect(w.getComponent(SAutoRefresh).props('modelValue')).toBe(10)
    let answer = () => {}
    const next = { items: [user({ rpm_limit: 60, live: { rpm: 60, tpm: 0, concurrency: 2 } })], page: { page: 1, page_size: 20, total: 1 }, paged: true }
    mocks.list.mockImplementationOnce(() => new Promise((done) => (answer = () => done(next))))
    await pass(10_000)
    expect(mocks.list).toHaveBeenCalledTimes(2)
    expect(w.find('table[aria-busy], tbody tr.opacity-60').exists()).toBe(false)
    expect(pills(w)).toEqual(['1/4', '48/60', '900'])
    answer()
    await pass(0)
    expect(pills(w)).toEqual(['2', '60/60', '0'])
  })

  it('reloads on the button, the rows never dimmed', async () => {
    const w = await render()
    w.getComponent(SAutoRefresh).vm.$emit('refresh')
    await flushPromises()
    expect(mocks.list).toHaveBeenCalledTimes(2)
  })

  it.each(['edit', 'roles', 'pricing', 'password', 'balance'])('waits while the %s dialog is open', async (action) => {
    const w = await render()
    await w.get(`tbody [data-action="${action}"]`).trigger('click')
    await pass(60_000)
    expect(mocks.list).toHaveBeenCalledTimes(1)
  })

  it('goes on once the dialog is closed', async () => {
    const w = await render()
    await edit(w)
    await pass(60_000)
    w.getComponent(SFormModal).vm.$emit('update:open', false)
    await pass(10_000)
    expect(mocks.list).toHaveBeenCalledTimes(2)
  })
})
