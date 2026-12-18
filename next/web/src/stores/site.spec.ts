import { beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { createPinia, setActivePinia } from 'pinia'
import { DEFAULT_SITE_NAME, useSiteStore } from './site'

const api = vi.hoisted(() => ({ get: vi.fn() }))
vi.mock('@sub2api/host', async orig => ({ ...(await orig<object>()), api }))

const icon = () => document.querySelector<HTMLLinkElement>('link[rel~="icon"]')!

beforeEach(() => {
  setActivePinia(createPinia())
  api.get.mockReset()
  document.head.innerHTML = '<link rel="icon" type="image/svg+xml" href="/favicon.svg" />'
  document.title = 'sub2api'
})

describe('site store', () => {
  it('shows the default name and logo until something is configured', async () => {
    const site = useSiteStore()
    await nextTick()
    expect([site.name, site.savedName, site.logoUrl]).toEqual([DEFAULT_SITE_NAME, '', null])
    expect(document.title).toBe('sub2api')
    expect(icon().getAttribute('href')).toBe('/favicon.svg')
  })

  it('reads the site before sign-in and keeps the defaults when the read fails', async () => {
    api.get.mockResolvedValueOnce({ name: 'Acme AI', logo_url: '/api/v1/site/logo?v=abc' })
    const site = useSiteStore()
    await site.load()
    expect(api.get).toHaveBeenCalledWith('/site')
    expect([site.name, site.logoUrl]).toEqual(['Acme AI', '/api/v1/site/logo?v=abc'])

    setActivePinia(createPinia())
    api.get.mockRejectedValueOnce(new Error('offline'))
    const fallback = useSiteStore()
    await expect(fallback.load()).resolves.toBeUndefined()
    expect([fallback.name, fallback.logoUrl]).toEqual([DEFAULT_SITE_NAME, null])
  })

  it('puts the name in the tab title and the logo in the tab icon, and restores both', async () => {
    const site = useSiteStore()
    site.apply({ name: 'Acme AI', logo_url: '/api/v1/site/logo?v=abc' })
    await nextTick()
    expect(document.title).toBe('Acme AI')
    expect(icon().getAttribute('href')).toBe('/api/v1/site/logo?v=abc')
    expect(icon().hasAttribute('type')).toBe(false)

    site.apply({ name: '  ', logo_url: null })
    await nextTick()
    expect(site.name).toBe(DEFAULT_SITE_NAME)
    expect(document.title).toBe('sub2api')
    expect(icon().getAttribute('href')).toBe('/favicon.svg')
    expect(icon().getAttribute('type')).toBe('image/svg+xml')
  })
})
