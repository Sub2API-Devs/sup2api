/** UTC as the Hub writes it; browsers list it without the area prefix, if at all. */
export const UTC_TIMEZONE = 'Etc/UTC'

/** IANA names of the form Area/City, sorted; aliases without an area are left out. */
export const IANA_TIMEZONES: readonly string[] = [
  ...new Set([UTC_TIMEZONE, ...Intl.supportedValuesOf('timeZone').filter((name) => name.includes('/'))])
].sort()
