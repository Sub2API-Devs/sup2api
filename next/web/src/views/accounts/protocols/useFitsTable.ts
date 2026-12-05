// Whether a table of `columns` protocol columns fits the element's width: the
// model matrix falls back to one line of chips per model when it does not,
// and always on a phone, so that it never scrolls sideways.
import { computed, onBeforeUnmount, onMounted, ref, type Ref } from 'vue'
import { useViewport } from '@sub2api/ui'

/** Room of the model column, the row's reset and a protocol column, in px. */
const MODEL_PX = 240
const RESET_PX = 72
const COLUMN_PX = 92

export function useFitsTable(el: Ref<HTMLElement | undefined>, columns: () => number) {
  const viewport = useViewport()
  const width = ref(0)
  let observer: ResizeObserver | undefined
  onMounted(() => {
    observer = new ResizeObserver(([entry]) => (width.value = entry.contentRect.width))
    if (el.value) observer.observe(el.value)
  })
  onBeforeUnmount(() => observer?.disconnect())
  return computed(() => !viewport.compact.value && width.value >= MODEL_PX + RESET_PX + columns() * COLUMN_PX)
}
