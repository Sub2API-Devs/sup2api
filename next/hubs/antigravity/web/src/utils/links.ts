/** The URL when it may be opened from the console: https and without credentials. Otherwise an empty string. */
export function safeExternalUrl(raw?: string | null): string {
  const text = (raw ?? '').trim()
  if (!URL.canParse(text)) return ''
  const url = new URL(text)
  return url.protocol === 'https:' && !url.username && !url.password ? url.href : ''
}
