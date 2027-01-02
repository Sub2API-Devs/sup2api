export type CallbackValidation = 'empty' | 'invalid' | 'denied' | 'no_code' | 'ok'

const QUOTES = /^["'<>`\s]+|["'<>`\s]+$/g

function paramsOf(query: string): URLSearchParams | null {
  return query.includes(';') || /%(?![0-9a-fA-F]{2})/.test(query) ? null : new URLSearchParams(query)
}

/** Checks a pasted OAuth callback address (or its bare query) the way the Hubs read it. */
export function validateCallbackUrl(raw: string): CallbackValidation {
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
  else if (text.includes('://') || (!text.includes('=') && text.includes('/'))) query = ''
  let params = paramsOf(query)
  if (!params) return 'invalid'
  if (!params.get('code') && !params.get('error') && fragment) params = paramsOf(fragment) ?? params
  if (params.get('error')?.trim()) return 'denied'
  return params.get('code')?.trim() ? 'ok' : 'no_code'
}
