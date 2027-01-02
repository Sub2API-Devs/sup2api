import type { ConverterProvider } from './accountTypes'

// ------------------------------------------------------------------ protocol conversion (CONVERT-MATRIX §2.3, §2.4, §7)

/** What a converted request may lose: allow serves and records losses; safe refuses the account when a
 *  tool definition, tool choice or tool call would be lost; strict refuses it on any loss. */
export type ConversionLossPolicy = 'allow' | 'safe' | 'strict'

/** Route grade: native, a converted grade, or local (count_tokens estimated by the core without an upstream). */
export type ConversionGrade = 'native' | 'good' | 'fair' | 'local'

export type ConversionLossCategory = 'tool' | 'reasoning' | 'image' | 'other'

/** Paths lost per category. */
export type ConversionLosses = Partial<Record<ConversionLossCategory, string[]>>

/** An account type refused for the request: by policy (policy, category, path) or not convertible (error). */
export interface ConversionRejection {
  type: string
  policy?: ConversionLossPolicy
  category?: ConversionLossCategory
  path?: string
  error?: string
}

/** The converter of one side of a recorded conversion: "core" or a plugin id, with the plugin's version. */
export type ConversionSide = Pick<ConverterProvider, 'provider'> & Partial<Pick<ConverterProvider, 'version'>>

/** Who wrote the answer the client got: the upstream's own bytes, or the account type's plugin. */
export type AnswerSource = 'passthrough' | 'plugin'

/** Kind of a conversion: "form" is an endpoint served by its form partner, the endpoint of the same protocol answering in the other stream form (formOf, e.g. Gemini generateContent ↔ streamGenerateContent); lossless and the core's, not a conversion between protocols (CONTRACTS §156.5). */
export type ConversionKind = 'form'

/** usage_logs.conversion: how the request was converted, what was lost and which account types were refused. */
export interface ConversionTrace {
  v: number
  /** Absent when no account served (all refused). */
  grade?: ConversionGrade
  /** "form": the endpoint was served by its form partner, the reply only changed stream form, nothing was converted between protocols (CONTRACTS §156). */
  kind?: ConversionKind
  /** Protocols passed through, client first. */
  hops?: string[]
  /** The converters that read the client's request and wrote the upstream one; absent on rows recorded before them. */
  inbound?: ConversionSide | null
  outbound?: ConversionSide | null
  /** Effective policy of the serving account. */
  policy?: ConversionLossPolicy
  lost?: ConversionLosses
  response_lost?: ConversionLosses
  /** Paths left out over the record's cap. */
  omitted?: number
  rejected?: ConversionRejection[]
}
