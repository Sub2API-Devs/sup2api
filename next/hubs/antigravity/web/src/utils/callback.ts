export type CallbackState = 'empty' | 'denied' | 'no_code' | 'ok'

const BARE_CODE = /^[\w/\-.~%]+$/

/** Judges what was pasted from the browser after signing in: the callback URL, its query, or the bare code. */
export function checkOAuthCallback(raw: string): CallbackState {
  const text = raw.trim()
  if (!text) return 'empty'
  if (!text.includes('?') && !text.includes('=')) return !text.includes('://') && BARE_CODE.test(text) ? 'ok' : 'no_code'
  const params = new URLSearchParams(text.slice(text.indexOf('?') + 1).split('#')[0])
  if (params.get('error')) return 'denied'
  return params.get('code') ? 'ok' : 'no_code'
}

/** What to send for a pasted callback. A code copied out of the address bar on its own is still URL-encoded. */
export function callbackPayload(raw: string): string {
  const text = raw.trim()
  return BARE_CODE.test(text) ? text.replace(/%2F/gi, '/') : text
}
