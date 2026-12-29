export type CallbackState = 'empty' | 'denied' | 'incomplete' | 'ok'

/** Judges what was pasted from the browser after signing in: the callback URL or its query. The Hub needs code and state. */
export function checkOAuthCallback(raw: string): CallbackState {
  const text = raw.trim()
  if (!text) return 'empty'
  const params = new URLSearchParams(text.slice(text.indexOf('?') + 1).split('#')[0])
  if (params.get('error')) return 'denied'
  return params.get('code')?.trim() && params.get('state')?.trim() ? 'ok' : 'incomplete'
}
