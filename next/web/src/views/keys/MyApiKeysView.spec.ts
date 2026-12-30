import { describe, expect, it } from 'vitest'
import { badge, choose, click, reloaded, render, renderPhone, rowOf, rows, tick, tid } from './testing/apiKeysView'
import { key, mocks, server } from './testing/apiKeysState'
import { flushPromises, type VueWrapper } from '@vue/test-utils'
import { rangeBounds } from '@sub2api/ui'
import ProblemIcon from '@/components/ProblemIcon.vue'
import KeyEditor from './KeyEditor.vue'
import KeyListChip from './KeyListChip.vue'

describe('API key list', () => {
  const headers = (w: VueWrapper) =>
    w
      .findAll('thead th')
      .map(th => th.text())
      .filter(Boolean)
  const DEFAULT_COLUMNS = ['名称', '状态', '额度与用量', '并发 / RPM / TPM', '账号分组', '密钥', '最近使用 / 过期', '操作']

  it('shows each key in the columns of the design, the models, IP limit and creation time hidden until asked for', async () => {
    const w = await render()
    expect(mocks.list).toHaveBeenCalledWith('/me/api-keys', expect.objectContaining({ page: 1, q: '', status: '', group_id: '' }))
    expect(headers(w)).toEqual(DEFAULT_COLUMNS)
    const row = rowOf(w, 'laptop')
    expect(badge(row)).toBe('已启用')
    expect(row.get(tid('key-quota-figures')).text().replace(/\s+/g, '')).toBe('$4.00/$10.00')
    expect(row.findAll('[data-limit]').map(p => p.text())).toEqual(['1', '12/60', '300'])
    expect(row.get(tid('group-badge')).text()).toBe('default×1')
    expect(row.get(tid('api-key')).text()).toBe('sk-s2a-lap07******')
    expect(row.get(tid('key-activity')).text()).toBe('从未永不过期')
    expect(w.get(tid('api-base')).text()).toContain(window.location.origin)
  })

  describe('with column choices saved in the browser', () => {
    const save = (table: Record<string, boolean>) =>
      localStorage.setItem('s2a.table-columns.v1:standalone', JSON.stringify({ 'my-api-keys': table }))

    it('shows the limits to who never chose about them, whatever else was chosen', async () => {
      save({ models: true, created_at: false, usage: false, last_used_at: true })
      expect(headers(await render())).toEqual([...DEFAULT_COLUMNS.slice(0, -1), '可用模型', '操作'])
    })

    it('keeps the limits hidden for who hid them', async () => {
      save({ limits: false })
      expect(headers(await render())).toEqual(DEFAULT_COLUMNS.filter(h => h !== '并发 / RPM / TPM'))
    })
  })

  it('marks a key with an IP allowlist beside its name, and lists its entries in the tooltip', async () => {
    const w = await render()
    const chip = rowOf(w, 'laptop').getComponent(KeyListChip)
    expect(chip.attributes('data-testid')).toBe('key-ip-badge')
    expect(chip.text()).toContain('IP ×1')
    expect(chip.props('items')).toEqual(['192.0.2.0/24'])
    expect(rowOf(w, 'ci-runner').find(tid('key-ip-badge')).exists()).toBe(false)
  })

  it('badges a key by what stops it: switched off, expired, quota used up', async () => {
    server.stored = [
      key({ id: 1, name: 'off', status: 'disabled', expires_at: '2020-01-01T00:00:00Z' }),
      key({ id: 2, name: 'late', expires_at: '2020-01-01T00:00:00Z', quota_used: '10' }),
      key({ id: 3, name: 'spent', quota_used: '10' })
    ]
    const w = await render()
    expect(rows(w).map(badge)).toEqual(['已禁用', '已过期', '额度用尽'])
    expect(rowOf(w, 'late').find('.text-red-600').exists()).toBe(true)
  })

  it('shows a key whose group was deleted with a problem icon in place of the group, and no platform to set up', async () => {
    server.stored = [key({ group_id: null, group_name: '', group_status: 'deleted', platforms: [] })]
    const w = await render()
    const row = rowOf(w, 'laptop')
    expect(row.find(tid('group-badge')).exists()).toBe(false)
    expect(row.getComponent(ProblemIcon).props()).toMatchObject({ text: '账号分组已删除，请重新选择账号分组', tone: 'danger' })
    expect(row.get(tid('key-quick-setup')).attributes('data-platforms')).toBe('')
    // The owner can still pick another group from the cell.
    expect(row.get(tid('key-group-switch')).attributes('disabled')).toBeUndefined()
  })

  it('shows the usage of each key today and in the last 30 days, and only the quota without the permission', async () => {
    server.stored = [key({ quota_limit: '0' }), key({ id: 8, name: 'capped' })]
    const w = await render()
    expect(mocks.get).toHaveBeenCalledWith(
      '/me/usage/summary',
      expect.objectContaining({ group_by: 'api_key', from: rangeBounds('30d').from })
    )
    const usage = rowOf(w, 'laptop').get(tid('key-usage')).text()
    for (const figure of ['$0.25', '3 次', '$1.50', '12 次']) expect(usage).toContain(figure)

    mocks.permissions.delete('usage:self:read')
    mocks.get.mockClear()
    const limited = await render()
    expect(limited.find(tid('key-usage')).exists()).toBe(false)
    expect(limited.find(tid('open-key-usage')).exists()).toBe(false)
    expect(headers(limited)).toEqual(DEFAULT_COLUMNS)
    expect(rowOf(limited, 'laptop').get(tid('key-quota')).text()).toBe('无限额度')
    expect(rowOf(limited, 'capped').get(tid('key-quota-figures')).text().replace(/\s+/g, '')).toBe('$4.00/$10.00')
    expect(mocks.get).not.toHaveBeenCalled()
  })

  it('opens the usage of a key in a drawer, 7 days first, then 30', async () => {
    const w = await render()
    expect(w.find(tid('key-usage-drawer')).exists()).toBe(false)
    await click(rowOf(w, 'laptop'), 'open-key-usage')
    expect(w.find(tid('key-usage-drawer')).exists()).toBe(true)
    const seven = new Date()
    seven.setHours(0, 0, 0, 0)
    seven.setDate(seven.getDate() - 6)
    for (const g of ['none', 'day', 'model'])
      expect(mocks.get).toHaveBeenCalledWith(
        '/me/usage/summary',
        expect.objectContaining({ api_key_id: '7', group_by: g, from: seven.toISOString() })
      )
    mocks.get.mockClear()
    await w.get(tid('key-usage-days')).findAll('input')[1].setValue(true)
    await flushPromises()
    expect(mocks.get).toHaveBeenCalledWith('/me/usage/summary', expect.objectContaining({ api_key_id: '7', group_by: 'day' }))
    expect(new Date(mocks.get.mock.calls[0][1].from).getTime()).toBeLessThan(seven.getTime())
  })
})

describe('API key list filters', () => {
  it('searches by what is typed, from the first page', async () => {
    const w = await render()
    await w.get(tid('key-search')).setValue(' lap ')
    await reloaded({ q: 'lap', page: 1 })
  })

  it('searches a pasted key by its prefix only, the box keeping what was pasted', async () => {
    const w = await render()
    const pasted = `sk-s2a-lap07${'x'.repeat(35)}`
    await w.get(tid('key-search')).setValue(pasted)
    await reloaded({ q: 'sk-s2a-lap07' })
    expect((w.get(tid('key-search')).element as HTMLInputElement).value).toBe(pasted)
    expect(JSON.stringify(mocks.list.mock.calls)).not.toContain('xxx')
  })

  it('filters by status and by group', async () => {
    const w = await render()
    expect(
      w
        .get(tid('key-status-filter'))
        .findAll('option')
        .map(o => o.text())
    ).toEqual(['全部状态', '已启用', '已禁用', '已过期'])
    await choose(w, 'key-status-filter', '已过期')
    await reloaded({ status: 'expired', group_id: '' })
    expect(
      w
        .get(tid('key-group-filter'))
        .findAll('option')
        .map(o => o.text())
    ).toEqual(['全部账号分组', 'default', 'vip'])
    await choose(w, 'key-group-filter', 'vip')
    await reloaded({ status: 'expired', group_id: 2 })
    await choose(w, 'key-status-filter', '全部状态')
    await reloaded({ status: '', group_id: 2 })
  })

  it('says that nothing matches when a search or filter comes up empty, and invites a first key only when there is none', async () => {
    server.matching = (_k, query) => !query.q && !query.status
    const w = await render()
    await w.get(tid('key-search')).setValue('nothing-like-it')
    await reloaded({ q: 'nothing-like-it' })
    await flushPromises()
    expect(w.get(tid('keys-empty-filtered')).text()).toContain('没有符合条件的 API Key')
    expect(w.find(tid('keys-empty')).exists()).toBe(false)

    await w.get(tid('key-search')).setValue('')
    await choose(w, 'key-status-filter', '已禁用')
    await reloaded({ q: '', status: 'disabled' })
    await flushPromises()
    expect(w.find(tid('keys-empty-filtered')).exists()).toBe(true)

    server.stored = []
    await choose(w, 'key-status-filter', '全部状态')
    await reloaded({ status: '' })
    await flushPromises()
    expect(w.find(tid('keys-empty-filtered')).exists()).toBe(false)
    expect(w.get(tid('keys-empty')).text()).toContain('还没有 API Key')
    await w.get(tid('keys-empty')).get('button').trigger('click')
    expect(w.getComponent(KeyEditor).props()).toMatchObject({ open: true, apiKey: null })
  })
})

describe('API key list on a phone', () => {
  it('shows a key as a card: name and status on top, the key under the name, the rest as labelled fields', async () => {
    const w = await renderPhone()
    const card = w.get('ul[role="list"] > li')
    const top = card.get(`#${card.attributes('aria-labelledby')}`).element.parentElement!
    expect(top.textContent).toContain('laptop')
    expect(top.querySelector(tid('status-badge'))?.textContent).toBe('已启用')
    expect(top.nextElementSibling!.querySelector(tid('api-key'))?.textContent).toContain('sk-s2a-lap07******')
    expect(card.findAll('dt').map(dt => dt.text())).toEqual(['额度与用量', '并发 / RPM / TPM', '账号分组', '最近使用 / 过期'])
    expect(card.findAll('button').map(b => b.text())).toEqual(expect.arrayContaining(['禁用', '编辑', '删除']))
    expect(card.find(tid('key-quick-setup')).exists()).toBe(true)
    expect(card.find('[role="switch"]').exists()).toBe(false)
  })

  it('keeps the models and IP limit, once asked for, behind the details of a card', async () => {
    localStorage.setItem('s2a.table-columns.v1:standalone', JSON.stringify({ 'my-api-keys': { models: true, ips: true } }))
    const w = await renderPhone()
    const card = w.get('ul[role="list"] > li')
    expect(card.find(tid('key-ip-restricted')).exists()).toBe(false)
    await card
      .findAll('button')
      .find(b => b.text() === '详情')!
      .trigger('click')
    expect(card.findAll('dt').map(dt => dt.text())).toEqual(expect.arrayContaining(['可用模型', 'IP 限制']))
    expect(card.get(tid('key-ip-restricted')).text()).toBe('1 条')
  })

  it('docks the bulk actions at the bottom once a card is ticked', async () => {
    const w = await renderPhone()
    expect(w.find(tid('key-bulk-bar')).exists()).toBe(false)
    await tick(w.get('ul[role="list"] > li'))
    const dock = w.get(tid('key-bulk-bar'))
    expect(dock.get(tid('bulk-menu')).text()).toContain('已选 1 项')
    expect(dock.findAll('button').map(b => b.text())).toEqual(expect.arrayContaining(['复制密钥', '启用', '禁用', '删除']))
  })
})
