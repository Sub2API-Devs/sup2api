import type { ApiClient, ProxyTicketSource } from '@sub2api/host'

/** Carries the proxy chosen in the account form, saved or not, to a plugin route (CONTRACTS §117). */
export const PROXY_TICKET_HEADER = 'X-Sub2API-Proxy-Ticket'

/** POSTs to a plugin route, with the ticket in its header when there is one. A source is asked for a fresh ticket. */
export async function postWithProxyTicket<T>(
  api: Pick<ApiClient, 'post'>,
  path: string,
  body: object,
  proxyTicket?: ProxyTicketSource | string
): Promise<T> {
  const ticket = (typeof proxyTicket === 'function' ? await proxyTicket() : (proxyTicket ?? '')).trim()
  return ticket ? api.post<T>(path, body, { headers: { [PROXY_TICKET_HEADER]: ticket } }) : api.post<T>(path, body)
}
