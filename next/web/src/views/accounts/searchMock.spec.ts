// @vitest-environment node
// The search of the account list in the dev mock holds to what the server
// answers: a q of digits, with or without the "#" the logs show, also finds
// the account of that id, listed first; the type counts agree.
import { beforeAll, describe, expect, it } from 'vitest'
import { mockServer, type MockServer } from '@/testing/mockServer'

let call: MockServer['call']
let admin = ''
beforeAll(async () => {
  let signIn: MockServer['signIn']
  ;({ call, signIn } = await mockServer('core', 'accounts', 'resources'))
  admin = await signIn('admin@example.com')
})

const data = async (url: string) => (await call('GET', url, undefined, admin)).body.data
const ids = async (q: string) => ((await data(`/accounts?page_size=200&q=${encodeURIComponent(q)}`)).data as Array<{ id: number }>).map(a => a.id)

describe('account search in the mock', () => {
  it('finds an account by its id, with or without "#"', async () => {
    expect(await ids('19')).toEqual([19])
    expect(await ids('#19')).toEqual([19])
    expect(await ids(' #13 ')).toEqual([13])
    expect((await data('/accounts/type-counts?q=%2319')).total).toBe(1)
  })

  it('lists the id first, then the names holding the digits', async () => {
    const res = await call('POST', '/accounts', { name: 'mirror-20', plugin_key: 'openai', type: 'apikey', credentials: { api_key: 'sk-mirror-20' } }, admin)
    expect(res.status).toBe(200)
    const mirror = res.body.data.id as number
    // The newer account would come first without the id's.
    expect(await ids('20')).toEqual([20, mirror])
    expect(((await data('/accounts?page_size=1&q=20')).data as Array<{ id: number }>).map(a => a.id)).toEqual([20])
    expect((await data('/accounts/type-counts?q=20')).total).toBe(2)
    expect(await ids('#20')).toEqual([20])
  })

  it('searches names only for other text', async () => {
    expect((await ids('claude-key')).sort()).toEqual([21, 22, 23, 24])
    expect(await ids('#claude')).toEqual([])
  })
})
