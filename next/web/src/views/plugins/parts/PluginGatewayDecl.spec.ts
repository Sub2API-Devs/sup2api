import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { i18n } from '@/i18n'
import { accountTypesOf } from '../pluginUtil'
import PluginGatewayDecl from './PluginGatewayDecl.vue'

vi.mock('@/composables/platforms', () => ({
  usePlatforms: () => ({
    load: vi.fn().mockResolvedValue(undefined),
    find: (id: string) =>
      id === 'anthropic'
        ? {
            id,
            label: 'Anthropic',
            endpoints: [
              { id: 'messages', method: 'POST', path: '/v1/messages', protocol: 'anthropic.messages', billing: 'usage' },
              { id: 'count_tokens', method: 'POST', path: '/v1/messages/count_tokens', protocol: 'anthropic.count_tokens', billing: 'free' }
            ]
          }
        : undefined
  })
}))
enableAutoUnmount(afterEach)

describe('plugin account platform hierarchy', () => {
  it('shows only declared endpoints underneath their platform', () => {
    const wrapper = mount(PluginGatewayDecl, {
      props: {
        platforms: [],
        accountTypes: accountTypesOf({
          accountTypes: [{ id: 'managed', label: 'Claude Code', platforms: [{ platform: 'anthropic', endpoints: ['messages'] }] }]
        })
      },
      global: { plugins: [i18n] }
    })
    const account = wrapper.get('[data-testid="plugin-account-type"]')
    expect(account.text()).toContain('Claude Code')
    const platform = account.get('[data-testid="plugin-account-platform"]')
    expect(platform.text()).toContain('Anthropic')
    expect(platform.get('[data-testid="plugin-account-endpoint"]').text()).toContain('POST /v1/messages')
    expect(platform.text()).not.toContain('count_tokens')
  })
  it('does not expand an unresolved endpoint ID into all platform endpoints', () => {
    const wrapper = mount(PluginGatewayDecl, {
      props: {
        platforms: [],
        accountTypes: accountTypesOf({ accountTypes: [{ id: 'key', platforms: [{ platform: 'anthropic', endpoints: ['unknown'] }] }] })
      },
      global: { plugins: [i18n] }
    })
    expect(wrapper.findAll('[data-testid="plugin-account-endpoint"]')).toHaveLength(0)
    expect(wrapper.text()).toContain('unknown')
  })
  it('marks the platforms of an account type whose answers the plugin writes itself', () => {
    const wrapper = mount(PluginGatewayDecl, {
      props: {
        platforms: [],
        accountTypes: accountTypesOf({ accountTypes: [{ id: 'bedrock', platforms: ['anthropic'] }, { id: 'key', platforms: ['anthropic'] }] }),
        answerModes: [
          { account_type: 'bedrock', platform: 'anthropic', answer: 'plugin' },
          { account_type: 'key', platform: 'anthropic', answer: 'passthrough' }
        ]
      },
      global: { plugins: [i18n] }
    })
    const [bedrock, key] = wrapper.findAll('[data-testid="plugin-account-type"]')
    expect(bedrock.get('[data-testid="plugin-answer-plugin"]').text()).toBe(i18n.global.t('plugins.answerPlugin'))
    expect(key.find('[data-testid="plugin-answer-plugin"]').exists()).toBe(false)
  })

  it('reads the same from a manifest: the answer of a platform entry, or of one of its endpoints', () => {
    const wrapper = mount(PluginGatewayDecl, {
      props: {
        platforms: [],
        accountTypes: accountTypesOf({
          accountTypes: [
            { id: 'bedrock', platforms: [{ platform: 'anthropic', answer: 'plugin' }] },
            { id: 'mixed', platforms: [{ platform: 'anthropic', answer: 'passthrough', answerByEndpoint: { messages: 'plugin' } }] },
            { id: 'key', platforms: [{ platform: 'anthropic', answer: 'passthrough' }] }
          ]
        })
      },
      global: { plugins: [i18n] }
    })
    const marked = wrapper.findAll('[data-testid="plugin-account-type"]').map(a => a.find('[data-testid="plugin-answer-plugin"]').exists())
    expect(marked).toEqual([true, true, false])
  })
})
