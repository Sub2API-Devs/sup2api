// The module-level host context. Kept apart from index.ts so SDK modules
// (urlState, useList) can read it without importing the package barrel.
import type { HostContext } from './index'

let ctx: HostContext | null = null

export function provideHost(c: HostContext | null) {
  ctx = c
}

/** Returns the active host context if initialized, or null (used by SDK composables in unit tests). */
export function peekHost(): HostContext | null {
  return ctx
}

/** Returns the host context (console or plugin code). */
export function useHost(): HostContext {
  if (!ctx) throw new Error('@sub2api/host: host context not initialised')
  return ctx
}
