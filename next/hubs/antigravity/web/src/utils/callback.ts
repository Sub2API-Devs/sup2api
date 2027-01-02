export type CallbackState = 'empty' | 'denied' | 'incomplete' | 'ok'

const QUOTES = /^["'<>`\s]+|["'<>`\s]+$/g

function paramsOf(query: string): URLSearchParams | null {
  return query.includes(';') || /%(?![0-9a-fA-F]{2})/.test(query) ? null : new URLSearchParams(query)
}

/** Judges what was pasted from the browser after signing in: the callback URL, its query, or its fragment. The Hub needs code and state. */
export function checkOAuthCallback(raw: string): CallbackState {
  let text = raw.trim().replace(QUOTES, '').replace(/&amp;/g, '&')
  if (!text) return 'empty'
  let fragment = ''
  const hash = text.indexOf('#')
  if (hash >= 0) {
    fragment = text.slice(hash + 1)
    text = text.slice(0, hash)
  }
  const q = text.indexOf('?')
  let query = text
  if (q >= 0) query = text.slice(q + 1)
  else if (text.includes('://') || !text.includes('=')) query = ''
  let params = paramsOf(query)
  if (!params) return 'incomplete'
  if (!params.get('code')?.trim() && !params.get('error')?.trim() && fragment) {
    params = paramsOf(fragment) ?? params
  }
  if (params.get('error')?.trim()) return 'denied'
  return params.get('code')?.trim() && params.get('state')?.trim() ? 'ok' : 'incomplete'
}
