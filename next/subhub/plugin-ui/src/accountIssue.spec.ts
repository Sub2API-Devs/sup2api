import { describe, expect, it } from 'vitest'
import { accountIssueLink, accountIssueText, parseAccountIssue, safeIssueUrl } from './accountIssue'

describe('account issues', () => {
  it('reads the error object of a Hub, bare or wrapped', () => {
    const error = {
      code: 'verification_required',
      message: 'Verification required / 需要二次验证',
      verify_url: 'https://accounts.example.com/v?x=1'
    }
    const issue = parseAccountIssue({ error })
    expect(issue).toEqual({ ...error, appeal_url: '' })
    expect(parseAccountIssue(error)).toEqual(issue)
    expect(accountIssueLink(issue!)).toEqual({ action: 'verify', url: error.verify_url })
    expect(accountIssueText(issue!, 'zh')).toBe('需要二次验证')
    expect(accountIssueText(issue!, 'en')).toBe('Verification required')
  })

  it('offers an appeal for a ban only when the upstream named a page', () => {
    const banned = parseAccountIssue({ code: 'account_banned', message: 'suspended', appeal_url: 'https://a.example.com/' })
    expect(accountIssueLink(banned!)).toEqual({ action: 'appeal', url: 'https://a.example.com/' })
    expect(accountIssueLink({ ...banned!, appeal_url: '' })).toBeNull()
    expect(accountIssueText(banned!, 'zh')).toBe('suspended')
  })

  it('ignores other errors', () => {
    for (const raw of [null, 'x', {}, { code: 'rate_limited' }, { error: { code: 'token_revoked' } }]) {
      expect(parseAccountIssue(raw)).toBeNull()
    }
  })

  it('lets only plain https links through', () => {
    for (const bad of ['javascript:alert(1)', 'http://a.example.com', 'https://u:p@a.example.com', '//a.example.com', '', 7]) {
      expect(safeIssueUrl(bad)).toBe('')
    }
    expect(safeIssueUrl(' https://a.example.com/x ')).toBe('https://a.example.com/x')
  })
})
