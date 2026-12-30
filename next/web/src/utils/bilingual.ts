// The Hub plugins word their messages "English / 中文". A detail after the
// Chinese half (": HTTP 407") belongs to both.
import { i18n } from '@/i18n'

const HAN = /\p{Script=Han}/u

/** The half of a bilingual message in the console's language; any other message as it is. */
export function localizedHalf(message: string, locale: string = i18n.global.locale.value): string {
  const at = message.indexOf(' / ')
  const [en, zh] = [message.slice(0, Math.max(at, 0)).trim(), message.slice(at + 3).trim()]
  if (!en || HAN.test(en) || !HAN.test(zh)) return message
  if (locale.startsWith('zh')) return zh
  const detail = /^[^:：]*: (.+)$/s.exec(zh)?.[1]
  return detail && !HAN.test(detail) ? `${en}: ${detail}` : en
}
