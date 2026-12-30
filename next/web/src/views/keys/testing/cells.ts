// Shared by the specs of the API key list's cells.
import type { DOMWrapper, VueWrapper } from '@vue/test-utils'
import type { ApiKey } from '@/api/types'

export const apiKey = (k: Partial<ApiKey> = {}) =>
  ({ id: 1, name: 'k', group_id: 1, key_prefix: 'sk', status: 'active', created_at: '', ...k }) as ApiKey

/** Opens the hover card of a cell from the keyboard and gives the element of it with this test id. */
export async function openCard(w: VueWrapper, focus: string, testid: string) {
  ;(w.get(focus) as DOMWrapper<HTMLElement>).element.focus()
  await w.vm.$nextTick()
  return document.querySelector(`[role="tooltip"] [data-testid="${testid}"]`)!
}
export const texts = (el: Element, selector: string) => [...el.querySelectorAll(selector)].map(x => x.textContent!.trim())
