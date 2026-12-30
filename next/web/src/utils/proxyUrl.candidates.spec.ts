import { expect, it } from 'vitest'
import { proxyURLCandidates } from './proxyUrl'

const each = (rest: string) => ['socks5', 'http', 'https'].map((p) => `${p}://${rest}`)

it.each<[string, string[]]>([
  ['', []],
  [' socks5h://u:p@h:1 ', ['socks5h://u:p@h:1']],
  ['h:1080', each('h:1080')],
  ['h:1080:user:p@s:s', ['h:1080:user:p@s:s']],
  ['h:1080:user:pa:ss/w', each('user:pa%3Ass%2Fw@h:1080')],
  ['us@er:p:w@h:1080', each('us%40er:p%3Aw@h:1080')],
  ['user@h:1080', each('user:@h:1080')],
  ['h', ['h']],
  ['h:port', ['h:port']],
  ['h:1080:user', ['h:1080:user']]
])('%s', (raw, want) => expect(proxyURLCandidates(raw)).toEqual(want))
