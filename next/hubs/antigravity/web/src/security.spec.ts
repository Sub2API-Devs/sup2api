import { mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { describe, expect, it } from 'vitest'
import ExternalLink from '@/components/ExternalLink.vue'
import { listShippedSources, readWebFile } from '@/testing/sources'
import { safeExternalUrl } from '@/utils/links'

describe('content security policy', () => {
  it('has only the module entry as script and nothing inline in index.html', () => {
    const html = readWebFile('index.html')
    expect(html.match(/<script[^>]*>[^<]*<\/script>/g)).toEqual(['<script type="module" src="/src/main.ts"></script>'])
    expect(html).not.toMatch(/<style|\son\w+=|https?:\/\//)
  })

  it('evaluates no text as code or markup and loads nothing from other hosts', () => {
    const forbidden = /\beval\(|new Function|v-html|innerHTML|window\.open|@import|url\(|src="http/
    expect(listShippedSources().filter((file) => forbidden.test(file.code)).map((file) => file.path)).toEqual([])
  })

  it('opens new tabs through ExternalLink only', () => {
    const users = listShippedSources().filter((file) => file.code.includes('_blank')).map((file) => file.path)
    expect(users).toEqual(['src/components/ExternalLink.vue'])
  })
})

describe('external links', () => {
  it.each([
    ['https://accounts.google.com/signin/continue?x=1', 'https://accounts.google.com/signin/continue?x=1'],
    [' https://support.google.com/appeal ', 'https://support.google.com/appeal'],
    ['http://accounts.google.com/', ''],
    ['javascript:alert(1)', ''],
    ['data:text/html,x', ''],
    ['//accounts.google.com/', ''],
    ['https://user:secret@accounts.google.com/', ''],
    ['https://user@accounts.google.com/', ''],
    ['', '']
  ])('%s opens as "%s"', (raw, expected) => {
    expect(safeExternalUrl(raw)).toBe(expected)
  })

  it('renders an https address as a new-tab link and any other as plain text', () => {
    const render = (url: string) => mount(ExternalLink, { props: { url, label: 'Go' }, global: { plugins: [ElementPlus] } })
    expect(render('https://accounts.google.com/v').get('a').attributes()).toMatchObject({
      href: 'https://accounts.google.com/v',
      target: '_blank',
      rel: 'noopener noreferrer'
    })
    const unsafe = render('javascript:alert(1)')
    expect(unsafe.find('a').exists()).toBe(false)
    expect(unsafe.html()).not.toContain('javascript')
  })
})
