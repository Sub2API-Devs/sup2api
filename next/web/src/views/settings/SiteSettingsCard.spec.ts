import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { ApiError } from '@sub2api/host'
import { i18n } from '@/i18n'
import { SITE_LOGO_MAX_BYTES, useSiteStore } from '@/stores/site'
import SiteSettingsCard from './SiteSettingsCard.vue'

const api = vi.hoisted(() => ({ get: vi.fn(), put: vi.fn(), del: vi.fn() }))
const toast = vi.hoisted(() => vi.fn())
const perms = vi.hoisted(() => ({ manage: true }))
vi.mock('@sub2api/host', async original => ({ ...(await original<object>()), api }))
vi.mock('@sub2api/ui', async original => ({ ...(await original<object>()), toast }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ has: (key: string) => perms.manage || key.endsWith(':read') }) }))
enableAutoUnmount(afterEach)

const LOGO = '/api/v1/site/logo?v=abc'

async function mountCard(view = { name: 'Acme AI', logo_url: null as string | null }) {
  api.get.mockResolvedValue(view)
  const w = mount(SiteSettingsCard, { global: { plugins: [i18n] } })
  await flushPromises()
  return w
}

/** Picks a file in the hidden input, as the browser does. */
async function pick(w: Awaited<ReturnType<typeof mountCard>>, file: File) {
  const input = w.get<HTMLInputElement>('[data-testid="site-logo-file"]')
  Object.defineProperty(input.element, 'files', { value: [file], configurable: true })
  await input.trigger('change')
  await flushPromises()
}

beforeEach(() => {
  vi.clearAllMocks()
  setActivePinia(createPinia())
  perms.manage = true
  i18n.global.locale.value = 'zh'
})

describe('site settings', () => {
  it('saves the trimmed name and applies the answer to the whole console', async () => {
    const w = await mountCard()
    expect(api.get).toHaveBeenCalledWith('/settings/site')
    const input = w.get<HTMLInputElement>('input[name="name"]')
    expect(input.element.value).toBe('Acme AI')
    expect(input.attributes('placeholder')).toBe('sub2api')
    expect(w.get('[data-testid="settings-save"]').attributes('disabled')).toBeDefined()

    api.put.mockResolvedValue({ name: 'Beta', logo_url: null })
    await input.setValue('  Beta ')
    await w.get('[data-testid="settings-save"]').trigger('click')
    await flushPromises()
    expect(api.put).toHaveBeenCalledWith('/settings/site', { name: 'Beta' })
    expect(useSiteStore().name).toBe('Beta')
    expect(toast).toHaveBeenCalledWith('已保存', 'success')
  })

  it('shows a refused name next to the field', async () => {
    const w = await mountCard()
    api.put.mockRejectedValue(new ApiError(400, { code: 'invalid_argument', message: 'invalid', details: { fields: [{ field: 'name', code: 'too_long', message: 'at most 64 characters' }] } }))
    await w.get('input[name="name"]').setValue('x')
    await w.get('[data-testid="settings-save"]').trigger('click')
    await flushPromises()
    expect(w.text()).toContain('at most 64 characters')
    expect(useSiteStore().name).toBe('Acme AI')
  })

  it('uploads a picked logo as the multipart field "file"', async () => {
    const w = await mountCard()
    api.put.mockResolvedValue({ name: 'Acme AI', logo_url: LOGO })
    const file = new File(['<svg/>'], 'logo.svg', { type: 'image/svg+xml' })
    await pick(w, file)
    const [path, body] = api.put.mock.calls[0]
    expect(path).toBe('/settings/site/logo')
    expect((body as FormData).get('file')).toBe(file)
    expect(useSiteStore().logoUrl).toBe(LOGO)
    expect(w.get('[data-testid="site-logo-image"]').attributes('src')).toBe(LOGO)
    expect(toast).toHaveBeenCalledWith('Logo 已更新', 'success')
  })

  it('refuses a logo over 1 MB before sending it', async () => {
    const w = await mountCard()
    await pick(w, new File([new Uint8Array(SITE_LOGO_MAX_BYTES + 1)], 'big.png', { type: 'image/png' }))
    expect(api.put).not.toHaveBeenCalled()
    expect(w.text()).toContain('文件超过 1 MB')
  })

  it('shows why the server refused a logo', async () => {
    const w = await mountCard()
    api.put.mockRejectedValue(
      new ApiError(400, {
        code: 'invalid_argument',
        message: 'invalid argument',
        details: { fields: [{ field: 'file', code: 'invalid', message: 'SVG refused: <script> is not allowed' }] }
      })
    )
    await pick(w, new File(['<svg><script/></svg>'], 'logo.svg', { type: 'image/svg+xml' }))
    expect(w.text()).toContain('SVG refused: <script> is not allowed')
    expect(w.text()).not.toContain('invalid argument')
    expect(useSiteStore().logoUrl).toBeNull()
  })

  it('shows an error without field details as it is', async () => {
    const w = await mountCard()
    api.put.mockRejectedValue(new ApiError(413, { code: 'payload_too_large', message: 'the logo is larger than 1 MB (1048576 bytes)' }))
    await pick(w, new File(['x'], 'logo.png', { type: 'image/png' }))
    expect(w.text()).toContain('the logo is larger than 1 MB')
  })

  it('restores the default logo with DELETE', async () => {
    const w = await mountCard({ name: '', logo_url: LOGO })
    expect(w.get('[data-testid="site-logo-upload"]').text()).toBe('更换')
    api.del.mockResolvedValue({ name: '', logo_url: null })
    await w.get('[data-testid="site-logo-remove"]').trigger('click')
    await flushPromises()
    expect(api.del).toHaveBeenCalledWith('/settings/site/logo')
    expect(useSiteStore().logoUrl).toBeNull()
    expect(w.find('[data-testid="site-logo-remove"]').exists()).toBe(false)
    expect(w.find('[data-testid="site-logo-default"]').exists()).toBe(true)
  })

  it('is read-only without settings:manage', async () => {
    perms.manage = false
    const w = await mountCard({ name: 'Acme AI', logo_url: LOGO })
    expect(w.get('input[name="name"]').attributes('disabled')).toBeDefined()
    for (const id of ['settings-save', 'site-logo-upload', 'site-logo-remove', 'site-logo-file']) {
      expect(w.find(`[data-testid="${id}"]`).exists()).toBe(false)
    }
    expect(w.get('[data-testid="site-logo-image"]').attributes('src')).toBe(LOGO)
  })
})
