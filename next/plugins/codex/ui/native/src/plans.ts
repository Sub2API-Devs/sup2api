// The ChatGPT plans and their names.
export const KNOWN_PLANS = [
  'free',
  'go',
  'plus',
  'pro',
  'prolite',
  'promax',
  'team',
  'self_serve_business_prolite',
  'self_serve_business_usage_based',
  'business',
  'ent26',
  'hc_consumption',
  'law',
  'finserv',
  'enterprise_cbp_automation',
  'enterprise_cbp_usage_based',
  'enterprise',
  'edu',
  'edu_plus',
  'edu_pro',
  'sci',
  'sci_plus',
  'guest',
  'free_workspace',
  'quorum',
  'k12'
] as const

const KNOWN_PLAN_SET = new Set<string>(KNOWN_PLANS)
const PLAN_ALIASES: Record<string, string> = {
  hc: 'enterprise',
  education: 'edu'
}

export function normalizePlanType(raw?: string | null): string {
  const s = (raw ?? '').trim().toLowerCase()
  return PLAN_ALIASES[s] ?? s
}

export function isKnownPlan(plan: string): boolean {
  return KNOWN_PLAN_SET.has(plan)
}

export function formatUnknownPlanLabel(raw?: string | null): string {
  const s = (raw ?? '').trim()
  if (!s) return ''
  return s
    .split(/[_\s-]+/)
    .filter(Boolean)
    .map((w) => w.charAt(0).toUpperCase() + w.slice(1).toLowerCase())
    .join(' ')
}
