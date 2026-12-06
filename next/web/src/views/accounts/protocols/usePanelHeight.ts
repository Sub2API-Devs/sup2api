// The height of a models panel opened inside the flow, kept as the panel
// resizes, which the rows below it move down by (flowLayout.flowGeometry).
import { onBeforeUnmount, ref, watch, type Ref } from 'vue'

/**
 * @param box the template ref of the panel: in a v-for, so a list, which Vue
 * changes in place as panels mount and unmount, so a deep ref; the height is
 * 0 with none shown.
 */
export function usePanelHeight(box: Readonly<Ref<readonly HTMLElement[]>>) {
  const height = ref(0)
  const measure = () => (height.value = box.value[0]?.offsetHeight ?? 0)
  const resized = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(measure)
  watch(() => box.value[0], (el, old) => {
    if (old) resized?.unobserve(old)
    if (el) resized?.observe(el)
    measure()
  }, { flush: 'post' })
  onBeforeUnmount(() => resized?.disconnect())
  return height
}
