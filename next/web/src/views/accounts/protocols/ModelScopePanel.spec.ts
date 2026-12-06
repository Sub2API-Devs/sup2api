import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { STagInput, STooltip } from '@sub2api/ui'
import { i18n } from '@/i18n'
import ModelScopePanel from './ModelScopePanel.vue'
import type { Scope } from './protocolScope'

enableAutoUnmount(afterEach)

const render = (props: { scope: Scope; served?: string[]; models?: string[]; onlyExit?: boolean; mapping?: Record<string, string> }) =>
  mount(ModelScopePanel, { props: { served: [], models: ['gpt-a', 'gpt-b'], ...props }, global: { plugins: [i18n] } })
const radios = (w: ReturnType<typeof render>) => w.findAll('input[type="radio"]')

describe('the models of an exit', () => {
  beforeEach(() => {
    i18n.global.locale.value = 'zh'
  })

  it('switches between every model and chosen ones', async () => {
    const w = render({ scope: 'all' })
    expect(w.findAll('label').map(l => l.text())).toEqual(['所有模型', '指定模型'])
    expect(w.find('button').exists()).toBe(false)
    await radios(w)[1].setValue()
    expect(w.emitted('scope')).toEqual([['some']])
    expect(w.find('[data-testid="protocol-only-exit"]').exists()).toBe(false)
  })

  it('chooses the models with chips of the model list, their mapping as a tooltip', async () => {
    const w = render({ scope: 'some', served: ['gpt-a'], mapping: { 'gpt-b': 'gpt-5' } })
    const chips = w.findAll('button')
    expect(chips.map(c => [c.text(), c.attributes('aria-pressed')])).toEqual([['gpt-a', 'true'], ['gpt-b', 'false']])
    expect(w.findAllComponents(STooltip).map(tip => tip.props('content'))).toEqual([undefined, 'gpt-b → gpt-5'])
    await chips[1].trigger('click')
    await chips[0].trigger('click')
    expect(w.emitted('models')).toEqual([[['gpt-a', 'gpt-b']], [[]]])
  })

  it('adds the models it serves out of the list (old data) as chips, to be seen and taken off', async () => {
    const w = render({ scope: 'some', served: ['gpt-a', 'legacy'] })
    const chips = w.findAll('button')
    expect(chips.map(c => [c.text(), c.attributes('aria-pressed')])).toEqual([['gpt-a', 'true'], ['gpt-b', 'false'], ['legacy', 'true']])
    await chips[2].trigger('click')
    expect(w.emitted('models')).toEqual([[['gpt-a']]])
  })

  it('takes typed models when the account lists none', () => {
    const w = render({ scope: 'some', served: ['x'], models: [] })
    expect(w.getComponent(STagInput).props('modelValue')).toEqual(['x'])
    w.getComponent(STagInput).vm.$emit('update:modelValue', ['x', 'y'])
    expect(w.emitted('models')).toEqual([[['x', 'y']]])
  })

  it('does not let the only exit be limited to chosen models, and says why', () => {
    const w = render({ scope: 'all', onlyExit: true })
    expect(radios(w)[1].attributes('disabled')).toBeDefined()
    expect(w.get('[data-testid="protocol-only-exit"]').text()).toBe('这是账号唯一的出口，要限定模型请直接改上面的模型列表')
  })

  it('shows an only exit saved for chosen models as it is, and lets it go back to every model', async () => {
    const w = render({ scope: 'some', served: ['gpt-a'], onlyExit: true })
    expect(radios(w).map(r => r.attributes('disabled'))).toEqual([undefined, undefined])
    expect(w.findAll('button')).toHaveLength(2)
    await radios(w)[0].setValue()
    expect(w.emitted('scope')).toEqual([['all']])
  })
})
