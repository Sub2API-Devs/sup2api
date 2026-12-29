import { getCurrentScope, onScopeDispose } from 'vue'

/**
 * Tells the answer to the latest request from the earlier ones: call next() before a request, and use its answer only
 * while the returned function says so. cancel() drops whatever is on its way, as does the end of the component.
 */
export function useLatest() {
  let latest = 0
  const cancel = () => {
    latest++
  }
  if (getCurrentScope()) onScopeDispose(cancel)
  return {
    next(): () => boolean {
      const mine = ++latest
      return () => mine === latest
    },
    cancel
  }
}
