import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { PluginConverter } from '@/api/types'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { i18n } from '@/i18n'
import UninstallModal from './UninstallModal.vue'

const mocks = vi.hoisted(() => ({ get: vi.fn(async (): Promise<unknown> => ({ protocols: [] })), perms: null as string[] | null }))
vi.mock('@sub2api/host', async (original) => ({ ...(await original<object>()), api: { del: vi.fn(), get: mocks.get } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ has: (p: string) => !mocks.perms || mocks.perms.includes(p) }) }))
enableAutoUnmount(afterEach)

const render = (hasDatabase: boolean, converters?: PluginConverter[]) =>
  mount(UninstallModal, { props: { open: true, pluginKey: 'guard', displayId: 'guard', name: 'Guard', hasDatabase, converters }, global: { plugins: [i18n], stubs: { teleport: true } } })

const protocol = (id: string, owner: string, extra: number, model_rule: number) => ({ protocol: id, label: { zh: id.toUpperCase(), en: id.toUpperCase() }, owner, accounts: { extra, model_rule, stale: 0 } })
beforeEach(() => {
  mocks.perms = null
  mocks.get.mockReset().mockResolvedValue({ protocols: [] })
})

describe('uninstall dialog', () => {
  it('names the tables purging drops and says the database identity goes either way', () => {
    i18n.global.locale.value = 'zh'
    const text = render(true).get('[data-testid="uninstall-purge"]').text()
    expect(text).toContain('清除数据：删除插件的表（plg_guard__ 开头）和 KV 数据')
    expect(text).toContain('插件的数据库身份不论勾选与否都会删除，重新安装时重建。')
  })

  it('speaks of the KV data alone for a plugin without a database', () => {
    i18n.global.locale.value = 'zh'
    const text = render(false).get('[data-testid="uninstall-purge"]').text()
    expect(text).toContain('清除数据：删除插件的 KV 数据')
    expect(text).not.toContain('表')
    expect(text).not.toContain('数据库身份')
  })

  // design #25 §UB.4.2
  it('says which protocols go back to their owners when the plugin replaces their converters', async () => {
    i18n.global.locale.value = 'zh'
    const w = render(false, [
      { protocol: 'openai.chat', side: 'inbound', state: 'replaced', owner: 'core', active_provider: 'guard' },
      { protocol: 'anthropic.messages', side: 'inbound', state: 'inactive', reason: 'owner_kept', owner: 'core', active_provider: 'core' }
    ])
    await flushPromises()
    expect(w.get('[data-testid="uninstall-revert"]').text()).toBe('卸载后，以下协议的入站转换器会自动回退到所有者：Chat Completions')
    expect(w.find('[data-testid="uninstall-orphaned"]').exists()).toBe(false)
  })

  it('names the protocols the plugin owns that accounts open, with how many accounts', async () => {
    i18n.global.locale.value = 'zh'
    mocks.get.mockResolvedValue({ protocols: [protocol('guard.talk', 'guard', 2, 1), protocol('guard.idle', 'guard', 0, 0), protocol('other.x', 'other', 5, 0)] })
    const w = render(false)
    await flushPromises()
    expect(mocks.get).toHaveBeenCalledWith('/protocols')
    expect(w.get('[data-testid="uninstall-orphaned"]').text()).toBe('卸载后这些协议没有转换器，已勾选它们的账号将不再经转换服务：GUARD.TALK（3 个账号）')
    expect(w.find('[data-testid="uninstall-revert"]').exists()).toBe(false)
  })

  it('leaves the warnings out for a plugin without converters, and when the protocols cannot be read', async () => {
    mocks.get.mockRejectedValue(new Error('boom'))
    const w = render(true)
    await flushPromises()
    expect(w.find('[data-testid="uninstall-revert"]').exists()).toBe(false)
    expect(w.find('[data-testid="uninstall-orphaned"]').exists()).toBe(false)
    mocks.perms = ['plugin:uninstall']
    mocks.get.mockClear()
    render(true)
    await flushPromises()
    expect(mocks.get).not.toHaveBeenCalled()
  })
})
