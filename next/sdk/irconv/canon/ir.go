package canon

import (
	"encoding/json"
	"fmt"
	"time"
)

// The reply of a conversion goes through one internal representation (IR,
// CONVERT-MATRIX §3): an eventReader per upstream protocol turns the events
// of an upstream reply into IR, an eventWriter per client protocol turns IR
// into the events of a client reply. The Reader and Writer of a protocol's
// sides (unit.go) are these two over the bytes of a reply (reply.go). The
// request goes through Request (req_canon.go).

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
	BlockEmbedding                  // the embedding vector of one input (Vector)
)

// Tool kinds of a BlockToolCall.
const (
	ToolFunction  = "function" // Args is JSON
	ToolCustom    = "custom"   // Args is the free-form input
	ToolWebSearch = "web_search"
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
	// MIME and Data (base64) hold a BlockImage; Revised is the prompt the
	// upstream rewrote and drew it from, when it says.
	MIME, Data string
	Revised    string
	// Vector is a BlockEmbedding: the embedding of the input whose number is
	// the block's (blocks numbered in input order).
	Vector []float32
	// Raw is a BlockOpaque as the upstream sent it; a writer drops it and
	// records the loss.
	Raw json.RawMessage
	// Signature is the upstream's own reasoning signature of the block (a
	// Gemini part's thoughtSignature, an Anthropic thinking block's
	// signature), the latest one when several parts carried one, as the
	// upstream sent it. Only an Anthropic writer sends one, a Gemini
	// signature as a gts1 value under SignedBy (CONVERT-MATRIX §9.10); other
	// writers drop it (§3.2, D8). A BlockToolCall has it from its
	// DeltaBlockStart on.
	Signature string
	// SignedBy is who issued Signature: the upstream's platform and the
	// gts1 binding of the account (Options.SignatureBinding), empty when
	// the account has none. The converter sets it on what a reader returns;
	// readers leave it empty.
	SignedBy Signer
	// GTS1 is the token the client is given for Signature, made by the core
	// for a writer that cannot make it (a plugin's, IR v1 client_token): a
	// tool call's is the id the client gets, any other block's stands where
	// the signature would. The built-in writers make their own and do not
	// read it; a reader leaves it empty.
	GTS1 string
	// Sealed is reasoning the upstream sent in a form only it can read, as
	// it sent it: an Anthropic redacted_thinking block, a Responses
	// reasoning item with encrypted_content. SealedBy is the platform that
	// sealed it ("anthropic", "openai"). No writer carries it to a client
	// of another platform.
	Sealed   json.RawMessage
	SealedBy string
	// Src is where the block sits in the upstream reply, without the
	// "response." prefix ("output[2]", "content[1]"); response loss paths
	// name it.
	Src string
}

// Citation is a url citation in one shape for all protocols. Start and End
// are character offsets into the block text, both 0 when the upstream gives
// none.
type Citation struct {
	URL, Title string
	Start, End int
}

// FinishReason is why the model stopped, in the four values every protocol
// can say (CONVERT-MATRIX §9.5). A reply the upstream failed does not
// finish: it ends with DeltaError.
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
	// word (end_turn, stop_sequence, max_tokens, tool_use, pause_turn,
	// refusal, model_context_window_exceeded); empty for another upstream
	// and for a word this package does not know. It says what Reason
	// cannot (a pause, which limit was hit); an Anthropic writer writes it
	// back.
	Anthropic string
	// Raw is the upstream's own reason, for logs and losses.
	Raw string
	// StopSequence is the matched stop sequence, if any.
	StopSequence string
}

// withTools is the finish of a reply that called tools: a natural stop is a
// tool-use stop, whatever word the upstream ended with (a pause is not a
// natural stop and stays).
func (f Finish) withTools() Finish {
	if f.Reason != FinishStop || f.Anthropic == "pause_turn" {
		return f
	}
	f.Reason = FinishToolUse
	if f.Anthropic != "" {
		f.Anthropic = "tool_use"
	}
	return f
}

// Signer is who issued a reasoning signature (IR v1 signed_by): only an
// upstream of the family reads it, and one issued under a binding only the
// account of that binding.
type Signer struct {
	// Family is the platform of the issuing upstream (platformGemini, ...).
	Family string
	// Binding is the gts1 binding of the issuing account; empty for a
	// signature that came back as the upstream wrote it, issuer unknown.
	Binding string
}

// signBy names the issuer of the block's signature, if it has one.
func (b *Block) signBy(by Signer) {
	if b.Signature != "" {
		b.SignedBy = by
	}
}

// hasState reports a block carrying reasoning state of its upstream: a
// signature or sealed reasoning. The state does not cross platforms; a
// writer that cannot carry it records a reasoning loss.
func (b *Block) hasState() bool { return b.Signature != "" || len(b.Sealed) > 0 }

// Usage is the token usage of a reply, in OpenAI terms: Input includes the
// cached tokens and Output the reasoning tokens. Set reports whether the
// upstream gave any.
type Usage struct {
	Set                                   bool
	Input                                 int64
	CacheRead, CacheWrite5m, CacheWrite1h int64
	Output                                int64
	Reasoning                             int64
	// CountOnly marks the answer of a count request (TaskCount): Input is
	// what the request would take, no tokens were used.
	CountOnly bool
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
// DeltaReasoningState and DeltaSealed may name any started block. DeltaText and
// DeltaReasoning both append to the block's Text.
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
	// GTS1 of a DeltaReasoningState: as in Block.
	GTS1     string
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
	// Code is the upstream's error code when it is a word of its own
	// (OpenAI's invalid_api_key, context_length_exceeded): it says what the
	// type alone does not, whether the account or the request is at fault
	// (AccountErrorCode).
	Code string
	// Retryable marks a reply the upstream ended without a usable answer
	// (an empty reply, a malformed tool call, a cut stream): another
	// attempt may succeed. JSON conversions return it as *RetryableError.
	Retryable bool
	// RetryAfter is how long the upstream asked to wait before another
	// request (a Google RetryInfo detail), 0 when it named none.
	RetryAfter time.Duration
}

func (e *UpstreamError) Error() string {
	return fmt.Sprintf("upstream error %d %s: %s", e.Status, e.Type, e.Message)
}

// eventReader turns one upstream protocol into IR. A reader emits DeltaUsage as
// soon as usage is known and DeltaFinish only at the protocol's end point
// (CONVERT-MATRIX §3.1). One eventReader serves one stream or one JSON body. A
// reader may also be a LossReporter for what the IR cannot hold (unmapped
// finish reasons, citations without a url).
type eventReader interface {
	// Event converts one upstream SSE event. ev.Data is only valid during
	// the call.
	Event(ev Event) ([]Delta, error)
	// End is called once when the upstream stream ended.
	End() ([]Delta, error)
	// JSON converts a complete non-stream upstream body.
	JSON(body []byte) (*Msg, error)
}

// eventWriter turns IR into one client protocol. It writes the terminal event at
// DeltaFinish and drops later deltas; End without a prior DeltaFinish is a
// conversion failure (the client sees a truncated stream). DeltaError is
// written as the client protocol's error event and ends the stream. One
// eventWriter serves one stream or one JSON body.
type eventWriter interface {
	Write(ds []Delta) ([]Event, error)
	End() ([]Event, error)
	JSON(m *Msg) ([]byte, error)
	// Losses lists the response losses (paths starting with "response.").
	Losses() []Loss
}
