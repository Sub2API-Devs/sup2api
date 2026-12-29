import { describe, expect, it } from 'vitest'
import { defineComponent, h, nextTick, reactive } from 'vue'
import { mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { OFFICIAL_CLIENT_PRESETS } from '@/utils/presets'
import ClientIdentityFields from './ClientIdentityFields.vue'

const mountFields = (props: { originator: string; userAgent: string }) =>
  mount(ClientIdentityFields, {
    props: {
      ...props,
      inheritFrom: 'default',
      fallbackOriginator: 'Codex Desktop',
      fallbackUserAgent: 'Codex Desktop/0.180.0 (default)'
    },
    global: { plugins: [ElementPlus] }
  })

describe('ClientIdentityFields', () => {
  it('shows the effective identity for display only while following the default', () => {
    const wrapper = mountFields({ originator: '', userAgent: '' })
    expect(wrapper.get('.el-radio-button.is-active').text()).toBe('跟随默认')
    expect(wrapper.get('.cxh-ua-code').text()).toBe('Codex Desktop/0.180.0 (default)')
    expect(wrapper.emitted()).not.toHaveProperty('update:originator')
    expect(wrapper.emitted()).not.toHaveProperty('update:userAgent')
  })

  it.each(['default', 'global'] as const)(
    'keeps an explicit custom choice while following the %s identity until values change elsewhere',
    async (inheritFrom) => {
      const identity = reactive({ originator: '', userAgent: '' })
      const Host = defineComponent(() => () =>
        h(ClientIdentityFields, {
          ...identity,
          inheritFrom,
          'onUpdate:originator': (val: string) => (identity.originator = val),
          'onUpdate:userAgent': (val: string) => (identity.userAgent = val)
        })
      )
      const wrapper = mount(Host, { global: { plugins: [ElementPlus] } })
      const customInputs = () => wrapper.findAll<HTMLInputElement>('.cxh-custom-inputs input')

      await wrapper.findAll('.el-radio-button input').at(-1)!.setValue(true)
      await nextTick()
      expect(wrapper.get('.el-radio-button.is-active').text()).toBe('自定义')
      expect(customInputs().map((input) => input.element.value)).toEqual([
        OFFICIAL_CLIENT_PRESETS[0].originator,
        OFFICIAL_CLIENT_PRESETS[0].userAgent
      ])

      await customInputs()[0].setValue('')
      await customInputs()[1].setValue('')
      expect(customInputs()).toHaveLength(2)

      const { originator, userAgent } = OFFICIAL_CLIENT_PRESETS[3]
      Object.assign(identity, { originator, userAgent })
      await nextTick()
      expect(wrapper.get('.el-radio-button.is-active').text()).toBe(OFFICIAL_CLIENT_PRESETS[3].label)
    }
  )

  it('offers the effective value as placeholder of a field left empty', () => {
    const wrapper = mountFields({ originator: '', userAgent: 'custom-agent/1.0' })
    const inputs = wrapper.findAll<HTMLInputElement>('.cxh-custom-inputs input')
    expect(inputs.map((input) => input.element.value)).toEqual(['', 'custom-agent/1.0'])
    expect(inputs[0].attributes('placeholder')).toBe('Codex Desktop')
  })
})
