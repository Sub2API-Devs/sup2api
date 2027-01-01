import { describe, expect, it } from 'vitest'
import { defineComponent, h, nextTick, reactive } from 'vue'
import { mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { OFFICIAL_CLIENT_PRESETS } from '@/utils/presets'
import ClientIdentityFields from './ClientIdentityFields.vue'

const mountFields = (props: { originator: string; userAgent: string; required?: boolean }) =>
  mount(ClientIdentityFields, { props, global: { plugins: [ElementPlus] } })

describe('ClientIdentityFields', () => {
  it('offers to follow the global identity unless an identity is required', () => {
    const labels = (required: boolean) =>
      mountFields({ originator: '', userAgent: '', required })
        .findAll('.el-radio-button')
        .map((button) => button.text())
    const presets = OFFICIAL_CLIENT_PRESETS.map((preset) => preset.label)
    expect(labels(false)).toEqual(['跟随全局', ...presets, '自定义'])
    expect(labels(true)).toEqual([...presets, '自定义'])
  })

  it.each([true, false])(
    'keeps an explicit custom choice (required: %s) until values change elsewhere',
    async (required) => {
      const identity = reactive({ originator: '', userAgent: '' })
      const Host = defineComponent(() => () =>
        h(ClientIdentityFields, {
          ...identity,
          required,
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

  it('asks for the User-Agent of a required identity, but not for the originator', async () => {
    const wrapper = mountFields({ originator: '', userAgent: 'custom-agent/1.0', required: true })
    expect(wrapper.text()).toContain('留空时按 User-Agent 推出')
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    await wrapper.findAll('.cxh-custom-inputs input')[1].setValue('  ')
    await wrapper.setProps({ userAgent: '  ' })
    expect(wrapper.get('[role="alert"]').text()).toBe('请填写 User-Agent，不能为空')
  })
})
