// What a protocol carries (its `domain`, as the server gives it on GET
// /protocols, GET /protocols/matrix and selectable_protocols): chat,
// images, embeddings, count_tokens, other. Conversions only pair within a
// task, so the protocols page and the account form list protocols grouped
// by it. Pure, but for the composable naming a domain.
import { useOptionalT } from '@/composables/optionalText'

/** The domains in the order they are listed; one the console does not know goes last. */
export const DOMAIN_ORDER = ['chat', 'images', 'embeddings', 'count_tokens', 'other'] as const

/** Rank of a domain in DOMAIN_ORDER; missing or unknown ones after "other". */
export function domainRank(domain: string | undefined | null): number {
  const i = DOMAIN_ORDER.indexOf((domain || 'other') as (typeof DOMAIN_ORDER)[number])
  return i < 0 ? DOMAIN_ORDER.length : i
}

export interface DomainGroup<T> {
  domain: string
  items: T[]
}

/** Items grouped by domain in DOMAIN_ORDER, keeping their order within a group; an item without a domain is "other". */
export function byDomain<T>(items: readonly T[], domainOf: (item: T) => string | undefined | null): DomainGroup<T>[] {
  const groups = new Map<string, T[]>()
  for (const item of items) {
    const d = domainOf(item) || 'other'
    if (!groups.has(d)) groups.set(d, [])
    groups.get(d)!.push(item)
  }
  return [...groups.entries()]
    .sort(([a], [b]) => domainRank(a) - domainRank(b) || a.localeCompare(b))
    .map(([domain, items]) => ({ domain, items }))
}

/** Name of a domain; one the console does not know shows as it is. */
export function useDomainName() {
  const tr = useOptionalT()
  return (domain: string | undefined | null) => tr(`protocols.domains.${domain || 'other'}`, undefined, domain || 'other')
}
