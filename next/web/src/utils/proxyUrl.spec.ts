import { describe, expect, it } from 'vitest'
import { formatProxyDisplayURL } from './proxyUrl'

describe('formatProxyDisplayURL', () => {
  it('omits userinfo altogether when neither username nor password is set', () => {
    expect(formatProxyDisplayURL({ protocol: 'http', host: 'isp.decodo.com', port: 10148, username: '', has_password: false })).toBe(
      'http://isp.decodo.com:10148'
    )
  })

  it('formats username without trailing colon when no password is stored', () => {
    expect(formatProxyDisplayURL({ protocol: 'http', host: 'isp.decodo.com', port: 10148, username: 'erio', has_password: false })).toBe(
      'http://erio@isp.decodo.com:10148'
    )
  })

  it('includes partially masked password while escaping special characters and brackets IPv6 hosts', () => {
    expect(
      formatProxyDisplayURL({
        protocol: 'http',
        host: 'isp.decodo.com',
        port: 10148,
        username: 'erio_us1',
        has_password: true,
        password_masked: 'Fg****Oi'
      })
    ).toBe('http://erio_us1:Fg****Oi@isp.decodo.com:10148')

    expect(
      formatProxyDisplayURL({
        protocol: 'socks5',
        host: 'isp.decodo.com',
        port: 1080,
        username: '',
        has_password: true,
        password_masked: 'Fg****Oi'
      })
    ).toBe('socks5://:Fg****Oi@isp.decodo.com:1080')

    expect(
      formatProxyDisplayURL({
        protocol: 'http',
        host: '::1',
        port: 8080,
        username: 'u@x',
        has_password: true,
        password_masked: 'p#****1'
      })
    ).toBe('http://u%40x:p%23****1@[::1]:8080')
  })
})
