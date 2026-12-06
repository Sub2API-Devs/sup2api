package canon

// SignatureCodec carries an upstream's reasoning signatures through a
// client that cannot hold them: a signature rides in a value the client
// sends back on its next turn, a tool call id or the signature of a
// thinking block. The core provides it (gts1, CONVERT-MATRIX §9.10); a
// protocol's sides only say where the values go. With no codec a signature
// that has no place in the client's protocol is a reasoning loss, and what
// the client sent back is taken as it is.
type SignatureCodec interface {
	// WrapThinking returns the value carrying signature as a thinking
	// signature, "" when the codec does not carry it (its issuer, its
	// form).
	WrapThinking(by Signer, signature string) string
	// WrapToolID returns id carrying signature, id itself when the codec
	// does not carry it.
	WrapToolID(id string, by Signer, signature string) string
	// UnwrapThinking reads a thinking signature a client sent back.
	UnwrapThinking(value string) (Signed, SigState)
	// UnwrapToolID reads a tool call id a client sent back.
	UnwrapToolID(id string) (Signed, SigState)
}

// SigState is what a value a client sent back is to a SignatureCodec.
type SigState uint8

const (
	// SigNone: not a value of the codec. It is the client's own: a
	// signature its upstream wrote, an id as it was issued.
	SigNone SigState = iota
	// SigOwn: a value of the codec, read. Whether its signature is replayed
	// is its issuer's to say (Signed.By against the account built for).
	SigOwn
	// SigForeign: a value of the codec that gives nothing back: cut short,
	// damaged, another deployment's. Its signature is not replayed and is a
	// reasoning loss; sending the value on as if the client's upstream had
	// written it would hand the upstream a broken signature.
	SigForeign
)

// Signed is what a SigOwn value carried.
type Signed struct {
	// ID is the tool call id as the upstream issued it (tool ids only).
	ID string
	// Signature is the upstream's signature, "" when the value carries
	// none this version reads.
	Signature string
	// By is who issued Signature.
	By Signer
}

// The codec of a nil SignatureCodec: nothing is wrapped, and nothing a
// client sends back is a value of it.

func wrapThinking(c SignatureCodec, by Signer, signature string) string {
	if c == nil || signature == "" {
		return ""
	}
	return c.WrapThinking(by, signature)
}

func wrapToolID(c SignatureCodec, id string, by Signer, signature string) string {
	if c == nil || signature == "" {
		return id
	}
	return c.WrapToolID(id, by, signature)
}

func unwrapThinking(c SignatureCodec, value string) (Signed, SigState) {
	if c == nil || value == "" {
		return Signed{}, SigNone
	}
	return c.UnwrapThinking(value)
}

func unwrapToolID(c SignatureCodec, id string) (Signed, SigState) {
	if c == nil || id == "" {
		return Signed{}, SigNone
	}
	return c.UnwrapToolID(id)
}
