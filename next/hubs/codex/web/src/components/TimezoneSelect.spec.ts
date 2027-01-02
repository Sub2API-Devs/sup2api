import { afterEach, describe, expect, it } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ElementPlus, { ElOption } from 'element-plus'
import { h } from 'vue'
import { IANA_TIMEZONES } from '@/utils/timezones'
import TimezoneSelect from './TimezoneSelect.vue'

enableAutoUnmount(afterEach)

describe('TimezoneSelect', () => {
  it('lists area names only, each once, and always UTC', () => {
    expect(IANA_TIMEZONES).toContain('Etc/UTC')
    expect(IANA_TIMEZONES).toContain('Asia/Shanghai')
    expect(IANA_TIMEZONES.filter((name) => !name.includes('/'))).toEqual([])
    expect(new Set(IANA_TIMEZONES).size).toBe(IANA_TIMEZONES.length)
  })

  it.each([
    ['server', 'Server time'],
    ['Asia/Shanghai', 'Asia/Shanghai'],
    ['Etc/UTC', 'Etc/UTC'],
    ['Mars/Base', 'Mars/Base']
  ])('shows %s as "%s" and offers the extra choice first', async (modelValue, shown) => {
    const wrapper = mount(TimezoneSelect, {
      props: { modelValue },
      slots: { default: () => h(ElOption, { value: 'server', label: 'Server time' }) },
      global: { plugins: [ElementPlus] }
    })
    await flushPromises()
    expect(wrapper.get('.el-select__placeholder').text()).toContain(shown)
    expect(wrapper.findAllComponents(ElOption).map((opt) => opt.props('value'))).toEqual(['server'])
    await wrapper.get('.el-select__wrapper').trigger('click')
    expect(wrapper.findAllComponents(ElOption).map((opt) => opt.props('value'))).toEqual(['server', ...IANA_TIMEZONES])
  })
})
