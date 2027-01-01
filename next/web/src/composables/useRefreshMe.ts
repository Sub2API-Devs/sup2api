import { api } from '@sub2api/host'
import type { Me } from '@/api/types'
import { useAuthStore } from '@/stores/auth'

/**
 * Rereads GET /me for the caller's current rate caps and use. A failure keeps
 * what is shown; an answer overtaken by another change of `auth.me` (a saved
 * profile, a sign-out) is dropped.
 */
export function useRefreshMe() {
  const auth = useAuthStore()
  return async () => {
    const before = auth.me
    try {
      const me = await api.get<Me>('/me')
      if (me && auth.me === before) auth.me = me
    } catch {
      // the page works with the /me of the sign-in
    }
  }
}
