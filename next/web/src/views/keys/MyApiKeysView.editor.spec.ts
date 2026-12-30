import { describe, expect, it } from 'vitest'
import { click, reloaded, render, rowOf, rows, tid } from './testing/apiKeysView'
import { key, mocks, server } from './testing/apiKeysState'
import { flushPromises, type VueWrapper } from '@vue/test-utils'
import KeyEditor from './KeyEditor.vue'

describe('API key editor in the list', () => {
  const issued = (w: VueWrapper) => w.find(tid('copy-plaintext')).element?.closest('[role="dialog"]')?.textContent ?? ''

  it('edits a key from its row in place', async () => {
    const w = await render()
    await click(rowOf(w, 'laptop'), 'edit-key')
    const editor = w.getComponent(KeyEditor)
    expect(editor.props()).toMatchObject({ open: true, apiKey: { id: 7 } })
    mocks.list.mockClear()
    editor.vm.$emit('saved', key({ name: 'renamed' }))
    await flushPromises()
    expect(rows(w)[0].text()).toContain('renamed')
    expect(mocks.toast).toHaveBeenCalledWith('已保存', 'success')
    expect(mocks.list).not.toHaveBeenCalled()
    expect(w.find(tid('copy-plaintext')).exists()).toBe(false)
  })

  it('creates a key with the same editor and shows its plaintext once, as created', async () => {
    const w = await render()
    await click(w, 'create-key')
    const editor = w.getComponent(KeyEditor)
    expect(editor.props()).toMatchObject({ open: true, apiKey: null })
    mocks.list.mockClear()
    editor.vm.$emit('saved', { ...key({ id: 10, name: 'new' }), key: 'sk-s2a-new10-plaintext' })
    await flushPromises()
    expect(mocks.list).toHaveBeenCalledTimes(1)
    expect(issued(w)).toContain('API Key 已创建')
    expect(issued(w)).toContain('sk-s2a-new10-plaintext')
    await click(w, 'close-key-issued')
    expect(w.find(tid('copy-plaintext')).exists()).toBe(false)
  })

  it('shows a regenerated key once, as regenerated, and its new prefix in the row', async () => {
    const w = await render()
    const row = rowOf(w, 'laptop')
    await click(row, 'reveal-api-key')
    expect(row.get(tid('api-key')).text()).toBe('secret-of-7')
    await click(row, 'edit-key')
    mocks.list.mockClear()
    w.getComponent(KeyEditor).vm.$emit('rotated', { ...key({ key_prefix: 'sk-s2a-rot07' }), key: 'sk-s2a-rot07-plaintext' })
    await flushPromises()
    expect(issued(w)).toContain('API Key 已重新生成')
    expect(issued(w)).not.toContain('已创建')
    expect(issued(w)).toContain('sk-s2a-rot07-plaintext')
    // The old key is no longer on show, and the plaintext is not kept on the row.
    expect(row.get(tid('api-key')).text()).toBe('sk-s2a-rot07******')
    expect(mocks.list).not.toHaveBeenCalled()
    expect(mocks.toast).not.toHaveBeenCalled()
  })

  describe('when the list reloaded while the editor was open', () => {
    /** Opens the editor on laptop, its key on show, then has the list reload behind it: the row is a new object. */
    async function editThenReload() {
      const w = await render()
      await click(rowOf(w, 'laptop'), 'reveal-api-key')
      await click(rowOf(w, 'laptop'), 'edit-key')
      await w.get(tid('key-search')).setValue('lap')
      await reloaded({ q: 'lap' })
      await flushPromises()
      expect(rowOf(w, 'laptop').get(tid('api-key')).text()).toBe('secret-of-7')
      mocks.list.mockClear()
      return w
    }

    it('takes the old key off show once it is regenerated: the row of now gets the new prefix', async () => {
      const w = await editThenReload()
      w.getComponent(KeyEditor).vm.$emit('rotated', { ...key({ key_prefix: 'sk-s2a-rot07' }), key: 'sk-s2a-rot07-plaintext' })
      await flushPromises()
      const row = rowOf(w, 'laptop')
      expect(row.get(tid('api-key')).text()).toBe('sk-s2a-rot07******')
      // Copying asks for the key again: the old plaintext is not kept.
      mocks.post.mockClear()
      await click(row, 'copy-api-key')
      expect(mocks.post).toHaveBeenCalledWith('/me/api-keys/7/reveal', {})
      expect(mocks.list).not.toHaveBeenCalled()
    })

    it('shows what was saved in the row of now', async () => {
      const w = await editThenReload()
      w.getComponent(KeyEditor).vm.$emit('saved', key({ name: 'laptop-2', quota_limit: '50' }))
      await flushPromises()
      expect(rowOf(w, 'laptop-2').get(tid('key-quota-figures')).text().replace(/\s+/g, '')).toBe('$4.00/$50.00')
    })

    it('shows a reset quota in the row of now and goes on editing that row', async () => {
      const w = await editThenReload()
      const editor = w.getComponent(KeyEditor)
      editor.vm.$emit('updated', key({ quota_used: '0' }))
      await flushPromises()
      expect(rowOf(w, 'laptop').get(tid('key-quota-figures')).text().replace(/\s+/g, '')).toBe('$0.00/$10.00')
      expect(editor.props()).toMatchObject({ open: true, apiKey: { id: 7, quota_used: '0' } })
    })

    it('fetches the list again when the key is no longer on the page', async () => {
      server.matching = (k, query) => !query.q || k.name.includes(String(query.q))
      const w = await render()
      await click(rowOf(w, 'laptop'), 'edit-key')
      await w.get(tid('key-search')).setValue('runner')
      await reloaded({ q: 'runner' })
      await flushPromises()
      mocks.list.mockClear()
      w.getComponent(KeyEditor).vm.$emit('rotated', { ...key({ key_prefix: 'sk-s2a-rot07' }), key: 'sk-s2a-rot07-plaintext' })
      await flushPromises()
      expect(mocks.list).toHaveBeenCalledTimes(1)
      expect(issued(w)).toContain('sk-s2a-rot07-plaintext')
    })
  })
})
