// The bodies and answers of a plugin consent: POST …/consent on a registered
// version, and an install carrying the consent (upload, install-from-market;
// CONTRACTS §5.7 "先授权再安装").
import type { ConverterChoices, ConverterWarning, NewPermissionRoles, PluginReview, PluginRoleGrant } from './types'

/** The body of POST …/consent, with the answers for the converters the version declares (kept on the version until it runs). */
export interface ConsentRequest extends ConverterChoices {
  grants: Array<{ permission: string; scope?: unknown }>
  denied: string[]
  new_permission_roles: NewPermissionRoles
}

/** The answer of POST …/consent. */
export interface ConsentResult {
  /** The grants this consent held back for a super admin's review (D2). */
  withheld?: PluginRoleGrant[]
  /** The converters of the version the consent's answers leave out of effect. */
  warnings?: ConverterWarning[]
}

/** The consent an install carries: what was approved, for the package reviewed (409 package_changed otherwise). */
export interface InstallConsent extends ConsentRequest {
  package_sha256: string
}

/** The answer of an install carrying a consent. */
export interface ConsentedInstall {
  review: PluginReview
  consent: ConsentResult
}
