import { describe, expect, it } from 'vitest'
import { newSpec } from './flowOps'
import { validateSpec } from './flowValidate'
import type { Spec, Stage } from './types'

// Auditors 1–3 are OpenAI, 4 is Jev, 5 a question-table LLM auditor.
const TYPES: Record<number, string> = { 1: 'openai_moderation', 2: 'openai_moderation', 3: 'openai_moderation', 4: 'typesafe', 5: 'llm_questions' }
const typeOf = (id: number) => TYPES[id]

const review = (...auditors: number[]): Stage => ({ auditors, combine: 'any' })
const fallback = (...auditors: number[]): Stage => ({ auditors, combine: 'any', fallback: true })
const spec = (...stages: Stage[]): Spec => ({ ...newSpec(), stages })
const codes = (s: Spec) => validateSpec(s, typeOf).map((i) => `${i.code}@${i.stage ?? ''}`)

describe('validateSpec', () => {
  it('accepts up to 4 stages of up to 4 auditors combined with any', () => {
    expect(codes(spec(review(1, 2, 3, 4), review(5), review(1), review(2)))).toEqual([])
  })

  it('reports more than 4 stages or more than 4 auditors in a stage', () => {
    expect(codes(spec(review(1), review(2), review(3), review(4), review(5)))).toEqual(['too_many_stages@'])
    const five = spec({ auditors: [1, 2, 3, 4, 5], combine: 'any' })
    expect(codes(five)).toEqual(['too_many_auditors@0'])
  })

  it('reports the retired settings of 0.15: all / at_least and fallback stages', () => {
    expect(codes(spec(review(1), fallback(2)))).toEqual(['fallback_retired@1'])
    expect(codes(spec({ auditors: [1, 2], combine: 'all' }, { auditors: [3, 4], combine: 'at_least', n: 1 }))).toEqual(['combine_retired@0', 'combine_retired@1'])
  })

  it('no longer takes a sample rate in the spec (a scheme sets it)', () => {
    expect(codes({ ...spec(review(1)), sample_rate: 100 } as Spec)).toEqual(['unknown_field@'])
  })

  it('takes fallback as a stage key and reports a value that is not a boolean', () => {
    expect(codes(spec(review(1), { ...review(2), fallback: false }))).toEqual([])
    const bad = spec(review(1), { ...review(2), fallback: 'yes' as unknown as boolean })
    expect(validateSpec(bad, typeOf)).toEqual([{ code: 'invalid_field', stage: 1, field: 'fallback' }])
  })
})
