import type { ProxyTicketSource } from '@sub2api/host'
import type { AuthCredentialsResponse, HubAuthPayload } from '../host'

/** What the account form gives each of its authorization panels. */
export interface AuthPanelProps {
  /** The hub account to authorize again; empty for a new one. */
  payload: HubAuthPayload
  /** Seals the proxy chosen in the account form, saved or not. */
  proxyTicket?: ProxyTicketSource
}

export interface AuthPanelEmits {
  (e: 'authorized', res: AuthCredentialsResponse): void
  /** An authorization was begun (true), or ended or given up (false). */
  (e: 'busy', busy: boolean): void
}
