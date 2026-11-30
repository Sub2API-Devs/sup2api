import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { ref } from 'vue'
import { cleanup } from '@sub2api/ui/testing'
import type { AccountTypeView, PluginHost } from '@sub2api/host'
import GrokBuildAuthForm from './GrokBuildAuthForm.vue'
import { setHost } from './host'
import { UUID_V4 } from './settings'

function accountType(type: string): AccountTypeView {
  return { plugin_key: 'grok_build', type }
}

function fakeHost(postImpl = vi.fn()): PluginHost {
  const notUsed = vi.fn(async () => {
    throw new Error('not used')
  })
  return {
    t: (key: string) => key,
    i18n: {
      locale: ref('en'),
      formatDateTime: (v: unknown) => `T(${Number(v)})`,
      formatNumber: (n: unknown, d?: number) => Number(n).toFixed(d ?? 0),
      formatMoney: (n: unknown, d?: number) => `$${Number(n).toFixed(d ?? 2)}`,
      t: (k: string) => k,
      text: (v: unknown) => String(v ?? ''),
    },
    pluginApi: { get: notUsed, post: postImpl, put: notUsed, patch: notUsed, delete: notUsed },
  } as unknown as PluginHost
}

afterEach(() => {
  setHost(null)
  cleanup()
})

describe('GrokBuildAuthForm', () => {
  it('pre-generates a UUID v4 agent_id on create, supports Regenerate and manual edit, and has no API Key input', async () => {
    const post = vi.fn().mockResolvedValue({
      credentials: {
        access_token: 'at-from-sso',
        email: 'sso@x.ai',
        agent_id: '99999999-9999-4999-8999-999999999999',
      },
    })
    setHost(fakeHost(post))

    const wrapper = mount(GrokBuildAuthForm, {
      props: {
        modelValue: {},
        accountType: accountType('grok_sso'),
        proxyTicket: async () => 'ticket-sso',
      },
    })

    expect(wrapper.find('[data-testid="grok-build-api-key"]').exists()).toBe(false)
    const agentInput = wrapper.get('[data-testid="grok-build-agent-id"]')
    const initialAgentId = (agentInput.element as HTMLInputElement).value
    expect(UUID_V4.test(initialAgentId)).toBe(true)

    const emitted = wrapper.emitted('update:modelValue')!
    expect(emitted[0][0]).toEqual({ agent_id: initialAgentId })

    // Regenerate produces a fresh UUID v4 immediately
    await wrapper.get('[data-testid="grok-build-agent-id-regenerate"]').trigger('click')
    const regeneratedAgentId = (agentInput.element as HTMLInputElement).value
    expect(UUID_V4.test(regeneratedAgentId)).toBe(true)
    expect(regeneratedAgentId).not.toBe(initialAgentId)

    // Invalid UUID fails validate()
    const vm = wrapper.vm as unknown as { validate: () => boolean }
    await agentInput.setValue('invalid-uuid')
    expect(vm.validate()).toBe(false)

    // Custom valid UUID v4 is forwarded on SSO convert and preserved in emitted credentials!
    const customAgentId = '550e8400-e29b-41d4-a716-446655440000'
    await agentInput.setValue(customAgentId)
    await wrapper.get('[data-testid="grok-build-sso-input"]').setValue('sso=cookie-val')
    await wrapper.get('[data-testid="grok-build-sso-convert"]').trigger('click')
    await flushPromises()

    expect(post).toHaveBeenCalledWith('/auth/sso/convert', {
      sso_token: 'sso=cookie-val',
      proxy_ticket: 'ticket-sso',
      agent_id: customAgentId,
    })
    expect(emitted.at(-1)![0]).toMatchObject({
      access_token: 'at-from-sso',
      email: 'sso@x.ai',
      agent_id: customAgentId,
    })
  })

  it('supports Team SSwitch on OAuth PKCE flow and renders external SLink + SCopyButton', async () => {
    const post = vi.fn().mockResolvedValue({
      session_id: 'sid-1',
      authorize_url: 'https://auth.x.ai/oauth2/authorize?state=abc',
      redirect_uri: 'http://127.0.0.1:56121/callback',
      expires_in: 1800,
    })
    setHost(fakeHost(post))

    const wrapper = mount(GrokBuildAuthForm, {
      props: {
        modelValue: {},
        accountType: accountType('grok_oauth'),
      },
    })

    const teamSwitch = wrapper.get('[data-testid="grok-build-oauth-team"]')
    await teamSwitch.setValue(true)

    await wrapper.get('[data-testid="grok-build-oauth-start"]').trigger('click')
    await flushPromises()
    expect(post).toHaveBeenCalledWith('/auth/oauth/start', { team: true })

    const openLink = wrapper.get('[data-testid="grok-build-oauth-open"]')
    expect(openLink.attributes('href')).toBe('https://auth.x.ai/oauth2/authorize?state=abc')
    expect(openLink.attributes('target')).toBe('_blank')
    expect(openLink.attributes('rel')).toBe('noopener noreferrer')
    expect(wrapper.find('[data-testid="grok-build-oauth-copy"]').exists()).toBe(true)
  })

  it('supports Team SSwitch on Device Code flow', async () => {
    const post = vi.fn().mockResolvedValue({
      session_id: 'dev-sid',
      user_code: 'ABCD-EFGH',
      verification_uri: 'https://accounts.x.ai/device',
      verification_uri_complete: 'https://accounts.x.ai/device?user_code=ABCD-EFGH',
      interval: 60,
      expires_in: 600,
    })
    setHost(fakeHost(post))

    const wrapper = mount(GrokBuildAuthForm, {
      props: {
        modelValue: {},
        accountType: accountType('grok_device'),
        proxyTicket: async () => 'ticket-dev',
      },
    })
    const agentId = (wrapper.get('[data-testid="grok-build-agent-id"]').element as HTMLInputElement).value

    await wrapper.get('[data-testid="grok-build-device-team"]').setValue(true)
    await wrapper.get('[data-testid="grok-build-device-start"]').trigger('click')
    await flushPromises()

    expect(post).toHaveBeenCalledWith('/auth/device/start', {
      team: true,
      proxy_ticket: 'ticket-dev',
      agent_id: agentId,
    })
    expect(wrapper.get('[data-testid="grok-build-device-code"]').text()).toBe('ABCD-EFGH')
    expect(wrapper.get('[data-testid="grok-build-device-url"]').attributes('target')).toBe('_blank')
  })

  it('forwards identity overrides when converting Web SSO cookie', async () => {
    const post = vi.fn().mockResolvedValue({
      credentials: {
        access_token: 'at-from-sso',
        email: 'sso@x.ai',
      },
    })
    setHost(fakeHost(post))

    const wrapper = mount(GrokBuildAuthForm, {
      props: {
        modelValue: {},
        accountType: accountType('grok_sso'),
        proxyTicket: async () => 'ticket-sso',
      },
    })
    const agentId = (wrapper.get('[data-testid="grok-build-agent-id"]').element as HTMLInputElement).value

    await wrapper.get('[data-testid="grok-build-client-version"]').setValue('1.0.99')
    await wrapper.get('[data-testid="grok-build-client-identifier"]').setValue('grok-custom')
    await wrapper.get('[data-testid="grok-build-user-agent"]').setValue('grok-custom/1.0.99')
    await wrapper.get('[data-testid="grok-build-sso-input"]').setValue('sso=cookie-val')
    await wrapper.get('[data-testid="grok-build-sso-convert"]').trigger('click')
    await flushPromises()

    expect(post).toHaveBeenCalledWith('/auth/sso/convert', {
      sso_token: 'sso=cookie-val',
      proxy_ticket: 'ticket-sso',
      client_version: '1.0.99',
      client_identifier: 'grok-custom',
      user_agent: 'grok-custom/1.0.99',
      agent_id: agentId,
    })
  })

  it('displays unclaimed server errors and reverts original credentials on cancel re-authorization', async () => {
    const post = vi.fn().mockResolvedValue({
      credentials: {
        access_token: 'new-token',
        email: 'new@x.ai',
        agent_id: '11111111-1111-4111-8111-111111111111',
      },
    })
    setHost(fakeHost(post))

    const originalCreds = {
      access_token: '******',
      refresh_token: '******',
      email: 'orig@x.ai',
      user_id: 'u-orig',
      agent_id: '550e8400-e29b-41d4-a716-446655440000',
    }
    const wrapper = mount(GrokBuildAuthForm, {
      props: {
        mode: 'edit',
        account: { id: 9, type: 'grok_sso', credentials: originalCreds },
        modelValue: { ...originalCreds },
        accountType: accountType('grok_sso'),
        errors: { access_token: 'token expired', base_url: 'bad url' },
      },
    })

    // Unclaimed access_token error is shown in server errors SAlert, while base_url is claimed by its SField.
    const errAlert = wrapper.get('[data-testid="grok-build-server-errors"]')
    expect(errAlert.text()).toContain('access_token')
    expect(errAlert.text()).toContain('token expired')
    expect(errAlert.text()).not.toContain('bad url')

    // Re-authorize with new SSO token preserves existing agent_id, then cancel re-authorization restores original masked tokens!
    await wrapper.get('[data-testid="grok-build-reauthorize"]').trigger('click')
    await wrapper.get('[data-testid="grok-build-sso-input"]').setValue('sso=fresh-cookie')
    await wrapper.get('[data-testid="grok-build-sso-convert"]').trigger('click')
    await flushPromises()

    const emitted = wrapper.emitted('update:modelValue')!
    expect(emitted.at(-1)![0]).toMatchObject({
      access_token: 'new-token',
      email: 'new@x.ai',
      agent_id: '550e8400-e29b-41d4-a716-446655440000',
    })

    await wrapper.get('[data-testid="grok-build-cancel-reauth"]').trigger('click')
    expect(emitted.at(-1)![0]).toEqual(originalCreds)
  })
})
