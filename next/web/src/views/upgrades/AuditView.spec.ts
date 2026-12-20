import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import { i18n } from '@/i18n'
import AuditView from './AuditView.vue'

const list = vi.hoisted(() => vi.fn(async (_path: string, q: { page: number; page_size: number }) => ({ items: [], page: { page: q.page, page_size: q.page_size, total: 200 }, paged: true })))
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { list } }))
enableAutoUnmount(afterEach)

/** Lets the URL writes and the navigations settle. */
async function settle() {
  for (let i = 0; i < 3; i++) {
    await flushPromises()
    await new Promise(r => setTimeout(r, 0))
  }
}

async function open(url: string) {
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/system/audit', component: AuditView }] })
  await router.push(url)
  const w = mount({ template: '<router-view />' }, { global: { plugins: [i18n, router] } })
  await settle()
  return { w, router }
}
const input = (w: Awaited<ReturnType<typeof open>>['w']) => w.get('[data-testid="audit-filter"] input')
async function search(w: Awaited<ReturnType<typeof open>>['w'], text: string) {
  await input(w).setValue(text)
  await w.get('[data-testid="audit-filter"]').trigger('submit')
  await settle()
}
const lastQuery = () => list.mock.lastCall?.[1]

describe('audit log page', () => {
  beforeEach(() => {
    list.mockClear()
    i18n.global.locale.value = 'en'
  })

  it('opens on the action and page of the URL', async () => {
    const { w } = await open('/system/audit?action=login&page=3')
    expect((input(w).element as HTMLInputElement).value).toBe('login')
    expect(list).toHaveBeenCalledTimes(1)
    expect(lastQuery()).toEqual({ action: 'login', page: 3, page_size: 20 })
  })

  it('searches from the first page: one navigation, the typed text kept', async () => {
    const { w, router } = await open('/system/audit?page=3')
    await search(w, 'login')
    expect(router.currentRoute.value.query).toEqual({ action: 'login' })
    expect(lastQuery()).toEqual({ action: 'login', page: 1, page_size: 20 })
    expect((input(w).element as HTMLInputElement).value).toBe('login')
  })

  it('restores the action and its page together on Back, with one load', async () => {
    const { w, router } = await open('/system/audit?action=login&page=3')
    await search(w, 'logout')
    expect(router.currentRoute.value.query).toEqual({ action: 'logout' })
    // The search replaced the entry; a page move pushes one to come back to.
    await router.push({ query: { action: 'login', page: '3' } })
    await settle()
    await router.push({ query: { action: 'logout' } })
    await settle()
    list.mockClear()
    router.back()
    await settle()
    expect(router.currentRoute.value.query).toEqual({ action: 'login', page: '3' })
    expect((input(w).element as HTMLInputElement).value).toBe('login')
    expect(list).toHaveBeenCalledTimes(1)
    expect(lastQuery()).toEqual({ action: 'login', page: 3, page_size: 20 })
  })
})

describe('audit log page past the end', () => {
  beforeEach(() => {
    list.mockClear()
    i18n.global.locale.value = 'en'
  })

  it('replaces a page past the end with the last page', async () => {
    list.mockImplementation(async (_path, q) => ({ items: q.page > 2 ? [] : ([{ id: 1 }] as any), page: { page: q.page, page_size: q.page_size, total: 25 }, paged: true }))
    const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/system/audit', component: AuditView }] })
    await router.push('/system/audit')
    await router.push('/system/audit?action=login&page=9')
    const w = mount({ template: '<router-view />' }, { global: { plugins: [i18n, router] } })
    await settle()
    expect(router.currentRoute.value.query).toEqual({ action: 'login', page: '2' })
    expect(lastQuery()).toEqual({ action: 'login', page: 2, page_size: 20 })
    // Replaced, not pushed: Back leaves the list instead of returning to page 9.
    router.back()
    await settle()
    expect(router.currentRoute.value.fullPath).toBe('/system/audit')
    w.unmount()
  })
})
