import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { ref } from 'vue'
import type { PluginHost } from '@sub2api/host'
import GrokBuildAuthForm from './GrokBuildAuthForm.vue'
import { setHost } from './host'

function fakeHost(postImpl = vi.fn()): PluginHost {
  const notUsed = vi.fn(async () => {
    throw new Error('not used')
  })
  return {
    t: (key: string) => key,
    i18n: {
      locale: ref('en'),
      formatDateTime: (v: unknown) => `T(${Number(v)})`,
      t: (k: string) => k,
      text: (v: unknown) => String(v ?? ''),
    },
    pluginApi: { get: notUsed, post: postImpl, put: notUsed, patch: notUsed, delete: notUsed },
  } as unknown as PluginHost
}

describe('GrokBuildAuthForm', () => {
  it('validates api key mode and emits api_key', async () => {
    setHost(fakeHost())

    const wrapper = mount(GrokBuildAuthForm, {
      props: {
        modelValue: {},
        accountType: { type: 'grok_apikey' },
      },
    })

    const vm = wrapper.vm as unknown as { validate: () => boolean }
    expect(vm.validate()).toBe(false)

    const input = wrapper.find('[data-testid="grok-build-api-key"]')
    await input.setValue('xai-secret-key')
    const emitted = wrapper.emitted('update:modelValue')
    expect(emitted).toBeTruthy()
    expect(emitted![0][0]).toMatchObject({ api_key: 'xai-secret-key' })
  })

  it('starts OAuth PKCE flow when clicking start button', async () => {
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
        accountType: { type: 'grok_oauth' },
      },
    })

    await wrapper.find('[data-testid="grok-build-oauth-start"]').trigger('click')
    await flushPromises()
    expect(post).toHaveBeenCalledWith('/auth/oauth/start', { team: false })
  })
})
