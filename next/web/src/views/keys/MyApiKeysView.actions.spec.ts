import { describe, expect, it } from 'vitest'
import { badge, choose, click, reloaded, render, rowOf, rows, tick, tid } from './testing/apiKeysView'
import { key, lastListQuery, mocks, patched, server } from './testing/apiKeysState'
import { flushPromises, type VueWrapper } from '@vue/test-utils'
import type { ApiKey } from '@/api/types'
import KeyGroupSwitch from './KeyGroupSwitch.vue'

describe('API key selection and bulk actions', () => {
  const bar = (w: VueWrapper) => w.find(tid('key-bulk-bar'))

  it('shows the bulk bar only while keys are ticked', async () => {
    const w = await render()
    expect(bar(w).exists()).toBe(false)
    await tick(rowOf(w, 'laptop'))
    await tick(rowOf(w, 'old-script'))
    expect(bar(w).text()).toContain('已选 2 项')
    expect(
      bar(w)
        .findAll('button')
        .map(b => b.text())
    ).toEqual(expect.arrayContaining(['复制密钥', '启用', '禁用', '删除']))
    await click(w, 'bulk-clear')
    expect(bar(w).exists()).toBe(false)
  })

  it('copies the ticked keys, skipping the legacy one', async () => {
    const w = await render()
    for (const name of ['laptop', 'old-script', 'ci-runner']) await tick(rowOf(w, name))
    await click(w, 'bulk-copy-keys')
    expect(mocks.post.mock.calls.map(([path]) => path).sort()).toEqual(['/me/api-keys/7/reveal', '/me/api-keys/8/reveal'])
    expect(mocks.copyText).toHaveBeenCalledWith('laptop\tsecret-of-7\nci-runner\tsecret-of-8')
    expect(mocks.toast).toHaveBeenCalledWith(expect.stringContaining('跳过 1 个'), 'success')
  })

  it('disables and enables the ticked keys, then reloads the list', async () => {
    mocks.patch.mockImplementation(async (path: string, body: Partial<ApiKey>) => patched(path, body))
    const w = await render()
    await tick(rowOf(w, 'laptop'))
    await tick(rowOf(w, 'ci-runner'))
    mocks.list.mockClear()
    await click(w, 'bulk-disable-keys')
    expect(mocks.patch.mock.calls).toEqual([
      ['/me/api-keys/7', { status: 'disabled' }],
      ['/me/api-keys/8', { status: 'disabled' }]
    ])
    expect(mocks.list).toHaveBeenCalledTimes(1)
    expect(rows(w).map(badge)).toEqual(['已禁用', '已禁用', '已启用'])
    await click(w, 'bulk-enable-keys')
    expect(mocks.patch).toHaveBeenLastCalledWith('/me/api-keys/8', { status: 'active' })
    expect(bar(w).text()).toContain('已选 2 项')
  })

  it('leaves alone the ticked keys that are in the state already, and says so when that is all of them', async () => {
    server.stored = [key(), key({ id: 8, name: 'paused', status: 'disabled' })]
    mocks.patch.mockImplementation(async (path: string, body: Partial<ApiKey>) => patched(path, body))
    const w = await render()
    await tick(rowOf(w, 'laptop'))
    await tick(rowOf(w, 'paused'))
    await click(w, 'bulk-disable-keys')
    expect(mocks.patch.mock.calls).toEqual([['/me/api-keys/7', { status: 'disabled' }]])
    mocks.patch.mockClear()
    mocks.list.mockClear()
    await click(w, 'bulk-disable-keys')
    expect(mocks.patch).not.toHaveBeenCalled()
    expect(mocks.list).not.toHaveBeenCalled()
    expect(mocks.toast).toHaveBeenLastCalledWith('所选密钥已是该状态', 'info')
    expect(bar(w).text()).toContain('已选 2 项')
  })

  it('drops the selection after switching keys on or off under a status filter: they left the list', async () => {
    server.matching = (k, query) => !query.status || k.status === query.status
    mocks.patch.mockImplementation(async (path: string, body: Partial<ApiKey>) => patched(path, body))
    const w = await render()
    await choose(w, 'key-status-filter', '已启用')
    await reloaded({ status: 'active' })
    await flushPromises()
    await tick(rowOf(w, 'laptop'))
    await tick(rowOf(w, 'ci-runner'))

    // Nothing to switch on among enabled keys: the selection stays for the action meant.
    await click(w, 'bulk-enable-keys')
    expect(bar(w).text()).toContain('已选 2 项')

    await click(w, 'bulk-disable-keys')
    expect(mocks.patch).toHaveBeenCalledTimes(2)
    expect(rows(w).map(r => r.text())).toEqual([expect.stringContaining('old-script')])
    expect(bar(w).exists()).toBe(false)
  })

  it('deletes the ticked keys once confirmed and takes them out of the selection', async () => {
    mocks.del.mockImplementation(async (path: string) => {
      server.stored = server.stored.filter(k => !path.endsWith(`/${k.id}`))
    })
    const w = await render()
    await tick(rowOf(w, 'laptop'))
    await tick(rowOf(w, 'ci-runner'))
    mocks.confirm.mockResolvedValueOnce(false)
    await click(w, 'bulk-delete-keys')
    expect(mocks.del).not.toHaveBeenCalled()

    await click(w, 'bulk-delete-keys')
    expect(mocks.del.mock.calls.map(([path]) => path)).toEqual(['/me/api-keys/7', '/me/api-keys/8'])
    expect(rows(w).map(r => r.text())).toEqual([expect.stringContaining('old-script')])
    expect(bar(w).exists()).toBe(false)
  })

  it('invites a first key only when the owner has none, not for an empty page of some', async () => {
    mocks.list.mockResolvedValue({ items: [], page: { page: 1, page_size: 20, total: 3 }, paged: true })
    const w = await render()
    expect(w.find(tid('keys-empty')).exists()).toBe(false)
    expect(w.find(tid('keys-empty-filtered')).exists()).toBe(false)
    expect(w.get('tbody').text()).toBe('暂无数据')
  })

  it('falls back to the last page when the page it is on was deleted whole, instead of inviting a first key', async () => {
    server.stored = Array.from({ length: 22 }, (_, i) => key({ id: i + 1, name: `key-${i + 1}` }))
    mocks.del.mockImplementation(async (path: string) => {
      server.stored = server.stored.filter(k => !path.endsWith(`/${k.id}`))
    })
    const w = await render()
    await w
      .get('nav')
      .findAll('button')
      .find(b => b.text() === '2')!
      .trigger('click')
    await flushPromises()
    expect(rows(w).map(r => r.text())).toEqual([expect.stringContaining('key-21'), expect.stringContaining('key-22')])
    for (const row of rows(w)) await tick(row)
    await click(w, 'bulk-delete-keys')
    expect(mocks.del).toHaveBeenCalledTimes(2)
    expect(lastListQuery().page).toBe(1)
    expect(rows(w)).toHaveLength(20)
    expect(w.find(tid('keys-empty')).exists()).toBe(false)
    expect(bar(w).exists()).toBe(false)
  })

  it('selects every result across pages with the filters in force', async () => {
    server.stored = Array.from({ length: 23 }, (_, i) => key({ id: i + 1, name: `key-${i + 1}` }))
    const w = await render()
    await choose(w, 'key-status-filter', '已启用')
    await w.get(tid('key-search')).setValue('key')
    await reloaded({ status: 'active', q: 'key' })
    await flushPromises()
    expect(rows(w)).toHaveLength(20)
    await tick(rows(w)[0])
    mocks.list.mockClear()
    await click(w, 'bulk-select-all')
    expect(mocks.list).toHaveBeenCalledWith('/me/api-keys', { q: 'key', status: 'active', group_id: '', page: 1, page_size: 200 })
    expect(bar(w).text()).toContain('23')
    expect(w.find(tid('bulk-select-all')).exists()).toBe(false)

    // The rows of the other page are acted on too.
    mocks.patch.mockResolvedValue({})
    await click(w, 'bulk-disable-keys')
    expect(mocks.patch).toHaveBeenCalledTimes(23)
  })

  it('starts a new selection when a filter changes: rows it hides would be acted on unseen', async () => {
    const w = await render()
    await tick(rowOf(w, 'laptop'))
    await choose(w, 'key-group-filter', 'vip')
    expect(bar(w).exists()).toBe(false)
    await reloaded({ group_id: 2 })
  })
})

describe('API key row actions', () => {
  it('disables and enables a key from its row in place', async () => {
    const w = await render()
    const row = rowOf(w, 'laptop')
    expect(row.get(tid('toggle-key')).text()).toBe('禁用')
    mocks.patch.mockResolvedValueOnce(key({ status: 'disabled' }))
    mocks.list.mockClear()
    await click(row, 'toggle-key')
    expect(mocks.patch).toHaveBeenCalledWith('/me/api-keys/7', { status: 'disabled' })
    expect(badge(row)).toBe('已禁用')
    expect(row.get(tid('toggle-key')).text()).toBe('启用')
    expect(mocks.toast).toHaveBeenCalledWith(expect.stringContaining('已停用'), 'success')

    mocks.patch.mockResolvedValueOnce(key())
    await click(row, 'toggle-key')
    expect(mocks.patch).toHaveBeenLastCalledWith('/me/api-keys/7', { status: 'active' })
    expect(badge(row)).toBe('已启用')
    expect(mocks.list).not.toHaveBeenCalled()
  })

  it('leaves the key as it was when the server refuses the change', async () => {
    const err = new Error('forbidden')
    mocks.patch.mockRejectedValueOnce(err)
    const w = await render()
    const row = rowOf(w, 'laptop')
    await click(row, 'toggle-key')
    expect(mocks.notifyError).toHaveBeenCalledWith(err)
    expect(badge(row)).toBe('已启用')
    expect(row.get(tid('toggle-key')).text()).toBe('禁用')
  })

  it('offers the row actions as words, only delete in red', async () => {
    const w = await render()
    const actions = rowOf(w, 'laptop').get('td.s-table-actions')
    expect(
      actions
        .findAll('button')
        .map(b => b.text())
        .filter(Boolean)
    ).toEqual(['禁用', '编辑', '删除'])
    expect(actions.find('[role="switch"], input[type="checkbox"]').exists()).toBe(false)
    expect(actions.get(tid('delete-key')).classes().join(' ')).toMatch(/red/)
    expect(actions.get(tid('edit-key')).classes().join(' ')).not.toMatch(/red/)
  })

  it('moves a key to another group in place', async () => {
    mocks.patch.mockResolvedValueOnce(key({ group_id: 2, group_name: 'vip' }))
    const w = await render()
    mocks.list.mockClear()
    // The menu itself is SDropdown's (it closes at once without layout here).
    const move = rowOf(w, 'laptop').getComponent(KeyGroupSwitch)
    expect(move.props('options')).toEqual([
      { value: 1, label: 'default · ×1 · anthropic' },
      { value: 2, label: 'vip · ×0.72 · 专属 · anthropic, openai' }
    ])
    move.vm.$emit('change', 2)
    await flushPromises()
    expect(mocks.patch).toHaveBeenCalledWith('/me/api-keys/7', { group_id: 2 })
    // The rate on the badge is the owner's own in the group, not its default.
    expect(rowOf(w, 'laptop').get(tid('group-badge')).text()).toBe('vip×0.72')
    expect(mocks.list).not.toHaveBeenCalled()
  })

  it('deletes a key once confirmed, out of the list and out of the selection', async () => {
    mocks.del.mockImplementation(async () => {
      server.stored = server.stored.filter(k => k.id !== 7)
    })
    const w = await render()
    await tick(rowOf(w, 'laptop'))
    mocks.confirm.mockResolvedValueOnce(false)
    await click(rowOf(w, 'laptop'), 'delete-key')
    expect(mocks.confirm).toHaveBeenCalledWith(expect.objectContaining({ message: expect.stringContaining('laptop'), danger: true }))
    expect(mocks.del).not.toHaveBeenCalled()

    await click(rowOf(w, 'laptop'), 'delete-key')
    expect(mocks.del).toHaveBeenCalledWith('/me/api-keys/7', undefined)
    expect(
      rows(w)
        .map(r => r.text())
        .join()
    ).not.toContain('laptop')
    expect(w.find(tid('key-bulk-bar')).exists()).toBe(false)
  })

  it('hands the quick setup the platforms the key reaches and opens the manual guide for it, with what its group serves', async () => {
    const w = await render()
    const setup = rowOf(w, 'ci-runner').get(tid('key-quick-setup'))
    expect(setup.attributes('data-platforms')).toBe('anthropic,openai')
    expect(w.find(tid('key-use-guide')).exists()).toBe(false)
    await setup.trigger('click')
    expect(w.get(tid('key-use-guide')).attributes()).toMatchObject({ 'data-key': '8', 'data-platforms': 'anthropic,openai', 'data-served': 'anthropic.messages,openai.chat' })
  })
})
