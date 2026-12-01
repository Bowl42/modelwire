package dialect

import (
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"
)

// The diagnosis of a request (Check) and of what a response writer cannot carry: the codecs' own types,
// so that a codec's report reaches the caller as it is.
type (
	// Issue is something that keeps a request from being sent as it is to a target, or a part of a
	// response a writer's dialect cannot carry: Code (stable; policy keys on it), Kind, Scope, Path,
	// Message, Source (the fact behind it), Status (for Restricted), and the Actions that would resolve it.
	Issue = wire.Issue
	// Note says how a request is translated where that is not plain (a level the model runs as another, a
	// mode sent as fields, a feature sent as a header): nothing is wrong, nothing changes.
	Note = wire.Note
	// Action is one way to resolve an issue: an ID Checked.Apply takes, Key (its name within the issue),
	// Impact, Reason and the Edits it makes together.
	Action = wire.Action
	// Edit is one change at a path of the request checked: Op EditRemove, EditSet to After, or
	// EditInsert of After; Before is the value there.
	Edit = wire.Edit
	// Kind is what is wrong: Unrepresentable, Unsupported, OverLimit, Required, Invalid, Restricted,
	// Undecided, Differs.
	Kind = wire.Kind
	// Scope is whose rule an issue applies: ScopeDialect (the wire format), ScopeModel, ScopeEndpoint,
	// ScopeAccount (the catalog's facts), ScopeCaller (what the caller states: WithCapabilities, the
	// model's overlay; Source.Ref says which).
	Scope = wire.Scope
	// Status says whether a Restricted issue's condition holds for the account: StatusUnknown,
	// StatusSatisfied, StatusUnsatisfied.
	Status = wire.Status
	// Impact says what taking an action does to the request, in words a policy keys on.
	Impact = wire.Impact
	// EditOp is what an edit does: EditRemove, EditSet, or EditInsert (a new list element before the one
	// the path names, in the request as checked).
	EditOp = wire.Op
	// Source is the fact behind an issue: the catalog model id, the fact's capability path, and the key
	// of the catalog source stating it (RefCaller for what WithCapabilities said, RefOverlay for the
	// model's overlay).
	Source = wire.Source
)

const (
	Unrepresentable = wire.Unrepresentable
	Unsupported     = wire.Unsupported
	OverLimit       = wire.OverLimit
	Required        = wire.Required
	Invalid         = wire.Invalid
	Restricted      = wire.Restricted
	Undecided       = wire.Undecided
	Differs         = wire.Differs

	ScopeDialect  = wire.ScopeDialect
	ScopeModel    = wire.ScopeModel
	ScopeEndpoint = wire.ScopeEndpoint
	ScopeAccount  = wire.ScopeAccount
	ScopeCaller   = wire.ScopeCaller

	RefCaller  = wire.RefCaller
	RefOverlay = wire.RefOverlay

	StatusUnknown     = wire.StatusUnknown
	StatusSatisfied   = wire.StatusSatisfied
	StatusUnsatisfied = wire.StatusUnsatisfied

	EditRemove = wire.OpRemove
	EditSet    = wire.OpSet
	EditInsert = wire.OpInsert

	ImpactRemovesInput             = wire.ImpactRemovesInput
	ImpactRemovesHistory           = wire.ImpactRemovesHistory
	ImpactRemovesSetting           = wire.ImpactRemovesSetting
	ImpactChangesGenerationControl = wire.ImpactChangesGenerationControl
	ImpactRemovesTool              = wire.ImpactRemovesTool
	ImpactChangesToolIdentity      = wire.ImpactChangesToolIdentity
	ImpactInsertsLimit             = wire.ImpactInsertsLimit
	ImpactChangesRepresentation    = wire.ImpactChangesRepresentation
	ImpactRemovesMetadata          = wire.ImpactRemovesMetadata
	ImpactChangesOutputFormat      = wire.ImpactChangesOutputFormat
	ImpactChangesOutputCount       = wire.ImpactChangesOutputCount
)

// IssueError is the error of NewRequest for a request with issues of the dialect's scope (what the
// dialect's format cannot carry, requires, or cannot read: nothing was rendered), and of EncodeResponse
// and a StreamWriter for content the dialect cannot carry and the caller did not allow (WithResponseLoss:
// nothing of it was written). Issues lists every one.
type IssueError struct {
	// API is the dialect name of the API that refused.
	API    string
	Issues []Issue
}

func (e *IssueError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %d issue", e.API, len(e.Issues))
	if len(e.Issues) != 1 {
		b.WriteByte('s')
	}
	b.WriteString(": ")
	for i, is := range e.Issues {
		if i > 0 {
			b.WriteString("; ")
		}
		fmt.Fprintf(&b, "%s (%s %s)", is, is.Kind, is.Code)
	}
	return b.String()
}

// ErrTruncated is wrapped by the error a stream returns when its input ends before the dialect's
// terminal event (a connection cut mid-stream); the error wraps io.ErrUnexpectedEOF too.
var ErrTruncated = wire.ErrTruncated

// ErrEventTooLarge is wrapped by the error a stream returns for an event larger than its maximum
// (WithMaxEvent; DefaultMaxEvent when not given): a RawStream's, a Stream's (ReadStream), and the
// records ReadEmbeddings and the result-file reader read.
var ErrEventTooLarge = wire.ErrEventTooLarge

// ErrMalformedEvent is wrapped by the error of a stream event whose data is not the JSON its dialect
// writes (a line of text, an HTML fragment, JSON cut short): a RawStream forwards such an event as it
// came, patched where the patch applies to it, with Facts.Malformed set, and drops it where the patch cannot
// be applied (WithForwardMalformed: forwarded unpatched; WithSkipBadEvents: the report decides).
var ErrMalformedEvent = wire.ErrMalformedEvent

// ErrMalformedBody is wrapped by the error of an image body read as it arrives (ReadImages) that is not
// one its dialect sends: a control character or a bad escape in a string, base64 that is not, JSON
// that is not, or the rest not what the dialect decodes. An error of the body's own reading is not
// wrapped so (a body cut short is io.ErrUnexpectedEOF), so that a caller tells the answer's fault from
// its own.
var ErrMalformedBody = wire.ErrMalformedBody

// DefaultMaxEvent is the largest stream event a stream reader accepts without WithMaxEvent: Amazon's
// event-stream messages carry at most 16 MB, and no server-sent event of the APIs read here is larger.
const DefaultMaxEvent = 16 << 20

// RawEvent is one stream event as it came on the wire: the server-sent event's name and data, or for
// an AWS event stream the event type and payload (an InvokeModelWithResponseStream chunk: the decoded
// bytes it carries). It is valid until the stream's next Next; a caller that keeps one copies it.
type RawEvent struct {
	Name string
	// Data is the event's data (an AWS event-stream chunk: the bytes it carries); a subslice of Frame where
	// the frame carries it as it is (a server-sent event with one data line, a ConverseStream event).
	Data []byte
	// Frame is the event's complete wire bytes as they are to be written (the server-sent event's lines
	// with the blank line that ends it, or the AWS event-stream message); RawWriter writes Frame as it is.
	// Nil: the writer frames Name, ID and Data.
	Frame []byte
	// ID is a server-sent event's id field, where it has one.
	ID []byte
	// Comment marks a server-sent-event comment line (a heartbeat); Data is its text.
	Comment bool
}

// A RawEvent is a codec's event: the conversion compiles only while the two have the same fields.
var _ = (*RawEvent)((*wire.RawEvent)(nil))

// Span is a part of a wire event's Data: Data[Start:End], with Reasoning set when the text spanned is
// reasoning, not the answer. It is the codecs' own span type, so that facts reach the caller without
// conversion.
type Span = wire.Span

// MaxTextSpans is the number of text spans Facts holds in Text; an event with more has the rest in
// MoreText.
const MaxTextSpans = 4

// Facts is what a wire event is, from the one scan of it, made on its bytes as they came: a patch
// applied after (WithPatch) changes the event written, never its facts. Its fields: Heartbeat, Content,
// Answer, ReasoningStart, Usage, FinalUsage, Terminal, Complete, Error (the error the event reports, the
// upstream's own and not sanitised), Model (the model the upstream named, before any rename), and the
// spans of its text (Text, Texts, MoreText; TextSpans). It is the codecs' own type, so that a stream
// hands it to the caller as it is, at no cost per event.
type Facts = wire.Facts

// ErrNotDialectBody is wrapped by the error ScanResponse and ReadRawResponse return for a 2xx body that
// is not an answer of the dialect: not JSON (an HTML page, text), or without the top-level members every
// answer of the dialect carries (Anthropic's "type": "message", a Chat Completions body's choices, a
// Responses body's "object": "response"): an error object, another dialect's answer. The error names the
// dialect and what the body lacks. Dialects whose answers are raw media (speech audio) have no shape to
// tell and take any body.
var ErrNotDialectBody = wire.ErrNotDialectBody

// ErrBodyTooLarge is wrapped by the error reading an upstream's answer returns when the body is larger
// than WithMaxBody allows (DefaultMaxBody when not given).
var ErrBodyTooLarge = wire.ErrBodyTooLarge
