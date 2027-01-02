// How the credentials of a fresh authorization replace the old ones while the account keeps its own client identity and
// automation settings.
import {
  AGENT_FIELDS,
  AUTOMATION_FIELDS,
  CODEX_FIELDS,
  hasAccountKey,
  HUB_ONLY_FIELDS,
  normalizeLegacyCredentials
} from './credentials'
import type { CodexCredentials } from './host'

function applyClientFields(out: Record<string, unknown>, src: Record<string, unknown> | null | undefined) {
  for (const k of AGENT_FIELDS) {
    if (src && k in src && typeof src[k] === 'string') out[k] = src[k]
    else delete out[k]
  }
  if (src && typeof src.pin_user_agent_version === 'boolean') {
    out.pin_user_agent_version = src.pin_user_agent_version
  } else {
    delete out.pin_user_agent_version
  }
  if (src && 'installation_id' in src && typeof src.installation_id === 'string') {
    out.installation_id = src.installation_id
  } else {
    delete out.installation_id
  }
}

/** Keeps what the operator picked, a time zone still to be chosen ('') included. */
function applyHubOnlyFields(out: Record<string, unknown>, src: Record<string, unknown> | null | undefined) {
  for (const k of HUB_ONLY_FIELDS) {
    if (src?.[k] !== undefined) out[k] = src[k]
  }
}

function applyAutomationFields(out: Record<string, unknown>, src: Record<string, unknown> | null | undefined) {
  for (const k of AUTOMATION_FIELDS) {
    const val = src?.[k]
    if (src && k in src && val !== undefined && val !== null && !(typeof val === 'string' && !val.trim())) {
      out[k] = typeof val === 'string' ? val.trim() : val
    } else {
      delete out[k]
    }
  }
}

/** Copies base credentials and applies per-account client & automation settings overrides from `from`. */
export function withAccountSettings(
  base: Record<string, unknown>,
  from: Record<string, unknown> | null | undefined
): Record<string, unknown> {
  const normBase = normalizeLegacyCredentials(base)
  const out: Record<string, unknown> = {}
  for (const k of CODEX_FIELDS) {
    if (k in normBase && normBase[k] !== undefined && normBase[k] !== null) {
      out[k] = normBase[k]
    }
  }
  const settingsSrc = from ? normalizeLegacyCredentials(from) : normBase
  applyClientFields(out, settingsSrc)
  applyAutomationFields(out, settingsSrc)
  applyHubOnlyFields(out, settingsSrc)
  return out
}

/** Replaces CODEX_FIELDS with `fresh` while keeping per-account client & automation settings overrides from `current`. */
export function mergeCredentials(
  current: Record<string, unknown> | null | undefined,
  fresh: CodexCredentials,
  options?: { keepExistingAgent?: boolean }
): Record<string, unknown> {
  const normCurrent = current ? normalizeLegacyCredentials(current) : undefined
  const normFresh = normalizeLegacyCredentials(fresh as unknown as Record<string, unknown>)
  const out: Record<string, unknown> = {}
  for (const k of CODEX_FIELDS) {
    const v = normFresh[k]
    if (v !== undefined && v !== null && !(typeof v === 'string' && !v.trim())) {
      out[k] = v
    }
  }

  const existingInstallId =
    typeof normCurrent?.installation_id === 'string' ? normCurrent.installation_id.trim() : ''
  const freshInstallId =
    typeof normFresh.installation_id === 'string' ? normFresh.installation_id.trim() : ''
  if (existingInstallId) {
    out.installation_id = existingInstallId
  } else if (freshInstallId) {
    out.installation_id = freshInstallId
  } else if (normCurrent && 'installation_id' in normCurrent && typeof normCurrent.installation_id === 'string') {
    out.installation_id = normCurrent.installation_id
  }

  const preserveExistingAgent = options?.keepExistingAgent === true || hasAccountKey(normCurrent)
  for (const k of AGENT_FIELDS) {
    if (normCurrent && k in normCurrent && typeof normCurrent[k] === 'string') {
      out[k] = normCurrent[k]
    } else if (!preserveExistingAgent && typeof normFresh[k] === 'string' && normFresh[k].trim()) {
      out[k] = normFresh[k]
    }
  }
  if (normCurrent && typeof normCurrent.pin_user_agent_version === 'boolean') {
    out.pin_user_agent_version = normCurrent.pin_user_agent_version
  } else if (!preserveExistingAgent && normFresh.pin_user_agent_version === true) {
    out.pin_user_agent_version = true
  }

  applyAutomationFields(out, normCurrent)
  applyHubOnlyFields(out, normCurrent)
  return out
}

/** Restores `original` when "Authorize again" discards `fresh`, keeping operator edits in `current`. */
export function revertAuthorizedCredentials(
  original: Record<string, unknown>,
  current: Record<string, unknown> | null | undefined,
  fresh?: CodexCredentials | null
): Record<string, unknown> {
  const normOrig = normalizeLegacyCredentials(original)
  const out = withAccountSettings(normOrig, current)
  const origInst = typeof normOrig.installation_id === 'string' ? normOrig.installation_id.trim() : ''
  if (!origInst && fresh?.installation_id && out.installation_id === fresh.installation_id) {
    delete out.installation_id
  }
  for (const k of AGENT_FIELDS) {
    if (!(k in normOrig) && fresh?.[k] && out[k] === fresh[k]) {
      delete out[k]
    }
  }
  if (
    !('pin_user_agent_version' in normOrig) &&
    fresh?.pin_user_agent_version !== undefined &&
    out.pin_user_agent_version === fresh.pin_user_agent_version
  ) {
    delete out.pin_user_agent_version
  }
  return out
}
