import type { LText } from './common'

// ------------------------------------------------------------------ environment variables (CONTRACTS §74.3)

/** A layer an environment variable can be set on. */
export type EnvironmentLayer = 'global' | 'group' | 'account'

/** The values set on one layer; an absent key follows the next layer. */
export type EnvironmentValues = Record<string, number>

/** A variable the core declares (GET /environment/variables). */
export interface EnvironmentVariable {
  key: string
  unit: 'seconds' | 'minutes' | 'count'
  min: number
  max: number
  name: LText
  help: LText
  layers: EnvironmentLayer[]
  /** The process environment variable the global layer falls back to; empty without a global layer. */
  process_env: string
}

// ------------------------------------------------------------------ notifications (CONTRACTS §74.4)

/** A channel a plugin delivers (GET /notifications/channels). */
export interface NotificationChannel {
  id: string
  plugin_key: string
  plugin_name: Record<string, string>
  label: Record<string, string>
  description: Record<string, string>
  recipient: 'email' | 'text'
}

export type NotificationStatus = 'pending' | 'sending' | 'sent' | 'failed'

/** One queued or delivered notification (GET /notifications). */
export interface NotificationRecord {
  id: number
  /** Plugin key, or "core". */
  source: string
  channel: string
  recipients: string[]
  subject: string
  body: string
  severity: 'info' | 'warning' | 'critical'
  status: NotificationStatus
  attempts: number
  last_error: string
  next_attempt_at: string
  created_at: string
  sent_at: string | null
  /** The kind of a converter notification; '' or absent for any other. */
  kind?: NotificationKind | ''
}

/** Notifications about protocol converters, sent to the holders of plugin:manage. */
export type NotificationKind = 'converter_inactive' | 'converter_reverted' | 'converter_unhealthy'
