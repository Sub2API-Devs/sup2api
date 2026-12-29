import { describe, expect, it } from 'vitest'
import { listShippedSources, readWebFile } from '@/testing/sources'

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

  it('opens new tabs through the ExternalLink of web-kit only', () => {
    expect(listShippedSources().filter((file) => file.code.includes('_blank')).map((file) => file.path)).toEqual([])
  })
})
