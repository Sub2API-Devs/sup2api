export type CallbackValidation = 'empty' | 'invalid' | 'denied' | 'no_code' | 'ok'

/** Checks a pasted OAuth callback address (or its bare query) the way the Hubs read it. */
export function validateCallbackUrl(raw: string): CallbackValidation {
  const text = raw.trim().replace(/^["'<>`\s]+|["'<>`\s]+$/g, '').replace(/&amp;/g, '&')
  if (!text) return 'empty'
  const [address, fragment = ''] = text.split(/#(.*)/s)
  const at = address.indexOf('?')
  const query = at >= 0 ? address.slice(at + 1) : address.includes('://') ? '' : address
  if (query.includes(';') || /%(?![0-9a-f]{2})/i.test(query)) return 'invalid'
  let params = new URLSearchParams(query)
  if (!params.get('code') && !params.get('error') && !fragment.includes(';')) params = new URLSearchParams(fragment)
  if (params.get('error')?.trim()) return 'denied'
  return params.get('code')?.trim() ? 'ok' : 'no_code'
}
