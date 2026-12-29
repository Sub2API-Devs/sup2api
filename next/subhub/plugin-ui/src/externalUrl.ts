/**
 * Returns raw when it is an https URL without credentials, else ''. The links come from a Hub or an upstream error text
 * and end up in an <a href> or window.open, so anything else ("javascript:", plain http) must not get through.
 * web-kit/src/utils/externalUrl.ts is the copy the Hub consoles use: change both together, copies.spec.ts compares them.
 */
export function safeExternalUrl(raw: unknown): string {
  if (typeof raw !== 'string') return ''
  try {
    const url = new URL(raw.trim())
    return url.protocol === 'https:' && !url.username && !url.password ? url.href : ''
  } catch {
    return ''
  }
}
