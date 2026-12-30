// The account editor's proxy (CONTRACTS §21.4): pick an existing one, or
// paste a URL. "url" sends proxy_url instead of proxy_id; the server parses
// it, reuses a matching proxy the caller can see or creates one, and answers
// proxy_created. Either one can be tested first, which also settles the
// protocol of a pasted one without a scheme (useAccountProxyTest).
// AccountProxyField renders it; the save, the model fetch and the native
// form's proxy tickets read the choice from here.
import { computed, ref, watch, type Ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@sub2api/host'
import type { AccountType } from '@/api/types'
import { localizedHalf } from '@/utils/bilingual'
import { fieldErrors } from '@/utils/errors'
import { looksLikeProxyURL, parseProxyURL } from '@/utils/proxyUrl'
import { useAccountProxyTest } from './useAccountProxyTest'

export type ProxyMode = 'existing' | 'url'
type T = ReturnType<typeof useI18n>['t']

export interface ProxyChoiceDeps {
  /** The form's proxy_id. */
  basic: { proxy_id: number | null }
  /** The editor's field errors: proxy_id / proxy_url land there. */
  errors: Ref<Record<string, string>>
  /** Pasting a URL may create a proxy: only with a proxy management key. */
  canPasteUrl: Ref<boolean>
  accountType: () => AccountType | null
  /** The account being edited; undefined for a new one. */
  accountId: () => number | undefined
}

/** Shape hint only (the server validates): '' once the text looks like scheme://host:port. */
function urlShapeHint(t: T, text: string): string {
  const raw = text.trim()
  if (!raw) return ''
  const r = parseProxyURL(raw)
  if (r.ok) return ''
  // host:port:user:pass and user:pass@host:port have no scheme: the test detects it.
  if (r.error === 'scheme') return looksLikeProxyURL(raw) ? t('accounts.proxyUrlSchemeHint') : t('accounts.proxyUrlProbeHint')
  if (r.error === 'port') return t('accounts.proxyUrlPortHint')
  if (r.error === 'extra') return t('accounts.proxyUrlExtraHint')
  return t('accounts.proxyUrlShapeHint')
}

/** Sets and clears single field errors of the editor. */
function fieldErrorEdit(errors: Ref<Record<string, string>>) {
  const set = (field: string, message: string) => (errors.value = { ...errors.value, [field]: message })
  return {
    set,
    /** Shows a server error that names the proxy under its field; whether it did. */
    refused(e: unknown): boolean {
      const fe = fieldErrors(e)
      const field = ['proxy_url', 'proxy_id'].find((k) => fe[k])
      if (field) set(field, fe[field])
      return !!field
    },
    clear(...keys: string[]) {
      if (keys.some((k) => errors.value[k])) errors.value = Object.fromEntries(Object.entries(errors.value).filter(([k]) => !keys.includes(k)))
    }
  }
}

/** Picking or pasting, and the pasted text; switching clears the proxy errors. */
function useProxyMode(canPasteUrl: Ref<boolean>, clearErrors: (...keys: string[]) => void) {
  const mode = ref<ProxyMode>('existing')
  const url = ref('')
  function setMode(m: string) {
    mode.value = m as ProxyMode
    clearErrors('proxy_url', 'proxy_id')
  }
  // The paste option withdrawn (permissions reloaded): back to picking one.
  watch(canPasteUrl, (ok) => {
    if (!ok && mode.value === 'url') setMode('existing')
  })
  /** Editing starts at "pick existing" with the current proxy selected. */
  function reset() {
    mode.value = 'existing'
    url.value = ''
  }
  return { mode, url, setMode, reset }
}

export function useProxyChoice(deps: ProxyChoiceDeps) {
  const { t } = useI18n()
  const { basic, errors } = deps
  const edit = fieldErrorEdit(errors)
  const { mode, url, setMode, reset } = useProxyMode(deps.canPasteUrl, edit.clear)
  /** The proxy_url that will be sent, or '' (existing mode / empty input). */
  const urlToSend = computed(() => (mode.value === 'url' ? url.value.trim() : ''))
  // The choice as the core takes it for an account not saved yet (models/fetch, proxy-ticket): a pasted
  // proxy_url is only parsed and used, nothing is looked up or created (CONTRACTS §21.2); proxy_id null is none.
  const choice = () => (urlToSend.value ? { proxy_url: urlToSend.value } : { proxy_id: basic.proxy_id })
  const issueTicket = proxyTicket(deps.accountType, edit.refused)
  const proxyTest = useAccountProxyTest({ accountType: deps.accountType, accountId: deps.accountId, mode, url, basic, showRefused: edit.refused, clearErrors: edit.clear })
  /** Before the choice is sent: a pasted proxy needs its protocol. False (with the error shown) when none connects. */
  async function resolve(): Promise<boolean> {
    const ok = await proxyTest.resolveScheme()
    if (!ok && !errors.value.proxy_url) edit.set('proxy_url', localizedHalf(proxyTest.result.value?.message ?? '') || t('accounts.proxyTest.noScheme'))
    return ok
  }
  return {
    mode, url, urlToSend, setMode, reset, choice, proxyTest, resolve,
    canPasteUrl: deps.canPasteUrl,
    error: computed(() => (mode.value === 'url' ? errors.value.proxy_url : errors.value.proxy_id)),
    urlHint: computed(() => urlShapeHint(t, url.value)),
    ticket: async () => {
      await resolve()
      return issueTicket(choice())
    }
  }
}

/**
 * The native form's `proxyTicket` (CONTRACTS §23.5, §117): a proxy ticket of
 * a choice, the form's current one taken by an authorization flow for every call it makes
 * to its plugin before the account exists. A refused choice is shown under
 * the proxy field too, and the error goes back to the form.
 */
function proxyTicket(accountType: () => AccountType | null, showRefused: (e: unknown) => boolean) {
  return async function ticket(choice: Record<string, unknown>): Promise<string> {
    const at = accountType()!
    try {
      const r = await api.post<{ ticket: string }>(`/account-types/${encodeURIComponent(at.plugin_key)}/${encodeURIComponent(at.type)}/proxy-ticket`, choice)
      return r.ticket
    } catch (e) {
      showRefused(e)
      throw e
    }
  }
}

export type ProxyChoice = ReturnType<typeof useProxyChoice>
