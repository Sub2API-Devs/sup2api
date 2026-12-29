import { ElMessage } from 'element-plus'
import { describe, expect, it, vi } from 'vitest'
import { testAccountLiveness } from './hub'

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' }
  })
}

describe('testAccountLiveness', () => {
  it('sends payload and normalizes full native model test fields in testAccountLiveness', async () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      jsonResponse({
        data: {
          ok: true,
          status: 'active',
          status_code: 200,
          transport: 'ws',
          model: 'gpt-6.3-astra',
          response_model: 'gpt-6.2-sol',
          latency_ms: 840,
          output_text: 'OK',
          input_tokens: 128,
          output_tokens: 6,
          reasoning_tokens: 0
        }
      })
    )

    const res = await testAccountLiveness(
      17,
      { model: 'gpt-6.3-astra', transport: 'ws', prompt: 'Reply with OK only.' },
      true
    )

    const [url, init] = fetchSpy.mock.calls[0]
    expect(url).toBe('/api/v1/accounts/17/test')
    expect(init?.method).toBe('POST')
    expect(JSON.parse(String(init?.body))).toEqual({
      model: 'gpt-6.3-astra',
      transport: 'ws',
      prompt: 'Reply with OK only.'
    })
    expect(res).toEqual({
      ok: true,
      status: 'active',
      status_code: 200,
      transport: 'ws',
      model: 'gpt-6.3-astra',
      response_model: 'gpt-6.2-sol',
      latency_ms: 840,
      output_text: 'OK',
      input_tokens: 128,
      output_tokens: 6,
      reasoning_tokens: 0,
      error_code: '',
      message: ''
    })
  })

  it('suppresses global ElMessage.error toast when testAccountLiveness is called with silent=true', async () => {
    vi.spyOn(ElMessage, 'error').mockReturnValue(undefined as never)
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      jsonResponse(
        {
          error: {
            code: 'model_not_available',
            message: '该订阅套餐不支持所选模型'
          }
        },
        403
      )
    )

    await expect(
      testAccountLiveness(17, { model: 'gpt-6.3-astra', transport: 'http' }, true)
    ).rejects.toMatchObject({
      code: 'model_not_available',
      status: 403
    })
    expect(ElMessage.error).not.toHaveBeenCalled()
  })
})
