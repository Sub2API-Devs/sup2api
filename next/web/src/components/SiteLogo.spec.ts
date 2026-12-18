import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { useSiteStore } from '@/stores/site'
import SiteLogo from './SiteLogo.vue'

enableAutoUnmount(afterEach)
beforeEach(() => setActivePinia(createPinia()))

describe('SiteLogo', () => {
  it('draws the default gradient "S" without a logo', () => {
    const w = mount(SiteLogo)
    expect(w.find('img').exists()).toBe(false)
    expect(w.get('[data-testid="site-logo-default"]').text()).toBe('S')
    expect(w.classes()).toContain('h-8')
  })

  it('shows the uploaded logo named after the site, and the "S" again when it cannot load', async () => {
    useSiteStore().apply({ name: 'Acme AI', logo_url: '/api/v1/site/logo?v=abc' })
    const w = mount(SiteLogo, { props: { size: 'lg' } })
    const img = w.get('img')
    expect(img.attributes()).toMatchObject({ src: '/api/v1/site/logo?v=abc', alt: 'Acme AI' })
    expect(img.classes()).toEqual(expect.arrayContaining(['object-contain', 'h-12']))
    await img.trigger('error')
    expect(w.find('img').exists()).toBe(false)
    expect(w.find('[data-testid="site-logo-default"]').exists()).toBe(true)
    // A new logo gets its own chance.
    useSiteStore().apply({ name: 'Acme AI', logo_url: '/api/v1/site/logo?v=def' })
    await w.vm.$nextTick()
    expect(w.get('img').attributes('src')).toBe('/api/v1/site/logo?v=def')
  })
})
