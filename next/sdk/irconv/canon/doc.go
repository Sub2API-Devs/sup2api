// Package canon is the in-process form of the conversion IR: the request a
// parser reads a client protocol into and a builder writes an upstream
// protocol from, and the reply a reader turns an upstream answer into and a
// writer turns into a client answer.
//
// It is not a stable API: it changes with the core. A plugin converter works
// on the wire format (sub2api.ir.v1, sdk/gen/irv1), which sdk/irconv/irwire
// maps to and from this form.
//
// For now the package holds the types only. They are the types of the
// core's converters (server/internal/gateway/convert: canonReq and its
// parts, Msg, Block, Delta), field for field with exported names; the
// protocol units move here next and use these in place of their own.
package canon
