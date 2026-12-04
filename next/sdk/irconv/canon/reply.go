package canon

import (
	"encoding/json"
	"fmt"
	"time"
)

// Msg is one complete model reply.
type Msg struct {
	ID, Model string
	Created   int64 // Unix seconds, 0 when unknown
	Blocks    []Block
	Finish    Finish
	Usage     Usage
}

// BlockKind is the kind of a reply Block.
type BlockKind uint8

const (
	BlockText      BlockKind = iota // assistant text
	BlockReasoning                  // reasoning text (summary or full)
	BlockToolCall                   // a function or custom tool call
	BlockRefusal                    // a refusal message
	BlockImage                      // an output image (base64)
	BlockOpaque                     // anything else, e.g. a server tool block
)

// Block is one content block of a reply. Only the fields of its Kind are
// set.
type Block struct {
	Kind BlockKind
	// Text is the text of a BlockText, BlockReasoning or BlockRefusal.
	Text string
	// ToolID, ToolName, ToolKind (ToolFunction or ToolCustom) and Args
	// describe a BlockToolCall.
	ToolID   string
	ToolName string
	ToolKind string
	Args     string
	// Annotations are the url citations of a BlockText.
	Annotations []Citation
	// MIME and Data (base64) hold a BlockImage.
	MIME, Data string
	// Raw is a BlockOpaque as the upstream sent it; a writer drops it and
	// records the loss.
	Raw json.RawMessage
	// Signature is the upstream's own reasoning signature of the block, the
	// latest one when several parts carried one, as the upstream sent it. A
	// BlockToolCall has it from its DeltaBlockStart on.
	Signature string
	// SignedBy is who issued Signature: the upstream's platform and the
	// gts1 binding of the account, empty when the account has none. The
	// converter sets it on what a reader returns; readers leave it empty.
	SignedBy Signer
	// Sealed is reasoning the upstream sent in a form only it can read, as
	// it sent it; SealedBy is the platform that sealed it.
	Sealed   json.RawMessage
	SealedBy string
	// Src is where the block sits in the upstream reply, without the
	// "response." prefix ("output[2]", "content[1]"); response loss paths
	// name it.
	Src string
}

// Signer is who issued a reasoning signature (IR v1 signed_by): only an
// upstream of the family reads it, and one issued under a binding only the
// account of that binding.
type Signer struct {
	// Family is the platform of the issuing upstream (PlatformGemini, ...).
	Family string
	// Binding is the gts1 binding of the issuing account; empty for a
	// signature that came back as the upstream wrote it, issuer unknown.
	Binding string
}

// Citation is a url citation in one shape for all protocols. Start and End
// are character offsets into the block text, both 0 when the upstream gives
// none.
type Citation struct {
	URL, Title string
	Start, End int
}

// FinishReason is why the model stopped, in the four values every protocol
// can say. A reply the upstream failed does not finish: it ends with
// DeltaError.
type FinishReason uint8

const (
	FinishStop    FinishReason = iota // natural end, stop sequence or pause
	FinishToolUse                     // stopped to call tools
	FinishLength                      // output or context limit
	FinishFilter                      // content filter or refusal
)

// Finish is the end of a reply.
type Finish struct {
	Reason FinishReason
	// Anthropic is the stop_reason of an Anthropic upstream, in its own
	// word; empty for another upstream. An Anthropic writer writes it back.
	Anthropic string
	// Raw is the upstream's own reason, for logs and losses.
	Raw string
	// StopSequence is the matched stop sequence, if any.
	StopSequence string
}

// Usage is the token usage of a reply, in OpenAI terms: Input includes the
// cached tokens and Output the reasoning tokens. Set reports whether the
// upstream gave any.
type Usage struct {
	Set                                   bool
	Input                                 int64
	CacheRead, CacheWrite5m, CacheWrite1h int64
	Output                                int64
	Reasoning                             int64
}

// DeltaOp is the kind of a stream Delta.
type DeltaOp uint8

const (
	DeltaStart          DeltaOp = iota // reply started: Start
	DeltaBlockStart                    // block Index started: Block
	DeltaText                          // text appended to block Index
	DeltaReasoning                     // reasoning text appended to block Index
	DeltaReasoningState                // block Index is signed: Text is the signature, SignedBy its issuer
	DeltaSealed                        // block Index carries sealed reasoning: Sealed, SealedBy
	DeltaArgs                          // tool arguments appended to block Index
	DeltaCitation                      // citation added to block Index: Cite
	DeltaBlockStop                     // block Index ended
	DeltaUsage                         // cumulative usage so far: Usage
	DeltaFinish                        // reply ended: Finish
	DeltaError                         // upstream failed: Err
)

// Delta is one step of a streamed reply. Blocks are sequential: a reader
// stops the open block before it starts the next, and DeltaText,
// DeltaReasoning, DeltaArgs and DeltaCitation only name the open block;
// DeltaReasoningState and DeltaSealed may name any started block.
type Delta struct {
	Op DeltaOp
	// Index numbers blocks from 0 in order of appearance.
	Index int
	// Block of a DeltaBlockStart: Kind, and ToolID, ToolName and ToolKind
	// for a tool call.
	Block *Block
	// Text is the increment of a DeltaText, DeltaReasoning or DeltaArgs, or
	// the signature of a DeltaReasoningState.
	Text string
	// SignedBy of a DeltaReasoningState, Sealed and SealedBy of a
	// DeltaSealed: as in Block.
	SignedBy Signer
	Sealed   json.RawMessage
	SealedBy string
	Cite     *Citation
	// Usage is cumulative; a later value replaces an earlier one.
	Usage  *Usage
	Finish *Finish
	Err    *UpstreamError
	// Start of a DeltaStart: ID, Model and Created.
	Start *Msg
}

// UpstreamError is an error the upstream reported in place of or within a
// reply.
type UpstreamError struct {
	Status  int // HTTP status or the protocol's error code, 0 when unknown
	Type    string
	Message string
	// Retryable marks a reply the upstream ended without a usable answer
	// (an empty reply, a malformed tool call, a cut stream): another
	// attempt may succeed.
	Retryable bool
	// RetryAfter is how long the upstream asked to wait before another
	// request (a Google RetryInfo detail), 0 when it named none.
	RetryAfter time.Duration
}

func (e *UpstreamError) Error() string {
	return fmt.Sprintf("upstream error %d %s: %s", e.Status, e.Type, e.Message)
}
