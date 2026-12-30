// Package subhubclient is what the thin platform plugins share to talk to
// their standalone hub services: the connection and its error texts, account
// binding and metadata sync, console authorization sessions, the gateway
// signature, the verdict on a hub's failed answers and the local per-model
// cooldown.
//
// A plugin builds one Client, which wires these parts to each other, and an
// AuthFlow for its authorization routes.
//
// It knows no platform. Everything that differs between hubs (names, key and
// header prefixes, signature tags) comes from an Identity.
//
// The contract between a hub and a plugin is plain HTTP: the status code, the
// standard Retry-After header and a standard error body
//
//	{"error": {"message": "...", "type": "...", "code": "account_banned", "appeal_url": "..."}}
//
// which is also what a hub writes into its SSE and WebSocket error frames.
// See Classifier for what each code means for the account.
//
// The module depends on the standard library, next/sdk and grpc only.
package subhubclient
