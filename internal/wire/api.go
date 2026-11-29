package wire

import (
	"fmt"
	"net/http"
	"sync"

	"github.com/Bowl42/modelwire/neutral"
)

// MetaReader is implemented by codecs whose publisher documents response headers beyond the request id
// and Retry-After (rate limits, a retry hint): ReadMeta returns m with what they say added. It must not
// allocate when none of them is present.
type MetaReader interface {
	ReadMeta(h http.Header, m neutral.Meta) neutral.Meta
}

// BetaHeaders is implemented by codecs whose API turns on features with a list header
// (anthropic-beta); Inbound.Betas reads it.
type BetaHeaders interface {
	BetaHeader() string
}

// SessionPlaces says where a dialect's request bodies can carry a session id, for Inbound.Session.
type SessionPlaces struct {
	// Metadata: metadata.session_id and the session inside metadata.user_id (Anthropic shapes).
	Metadata bool
	// SessionID: the top-level session_id (OpenRouter).
	SessionID bool
	// CacheKey: the top-level prompt_cache_key (OpenAI Chat Completions and Responses).
	CacheKey bool
}

// Sessions is implemented by codecs whose request bodies can carry a session id.
type Sessions interface {
	SessionPlaces() SessionPlaces
}

// SetupAPI builds a dialect.API from a codec: a is a new *dialect.API[Req, Resp, E] and c a codec
// implementing Endpoint[Req, Resp]; register files the API (dialect.Lookup) and the codec (CodecOf)
// under the codec's name. Package dialect sets it; package internal/apis calls it.
var SetupAPI func(a, c any, register bool)

// FullScan is a dialect.ReadOption that has ReadRaw scan every event in full, for tests; package dialect
// sets it.
var FullScan any

// MemosHeld is the number of shape memos streams hold (taken from the pool and not given back), for
// tests; package dialect sets it.
var MemosHeld func() int64

// SetReapPause sets a function the reaper runs as it takes a stream's shapes back, just before the stream
// may run again (nil for none), for tests; package dialect sets it.
var SetReapPause func(func())

// SetReapManual has the reaper look only when Reap asks (true), not on its timer, for tests that measure
// what parked streams hold at a fixed point; package dialect sets it.
var SetReapManual func(bool)

// Reap has the reaper look at the streams it lists once, now (SetReapManual); package dialect sets it.
var Reap func()

var (
	codecMu sync.RWMutex
	codecs  = map[string]any{}
)

// Register files a codec under its dialect name, for CodecOf; dialect registers each API's codec.
func Register(name string, c any) {
	codecMu.Lock()
	defer codecMu.Unlock()
	codecs[name] = c
}

// CodecOf returns the codec of a registered dialect as the contract C (Codec, Jobs, ...), for codecs that
// render through another dialect's codec and for codec tests.
func CodecOf[C any](name string) (C, error) {
	var zero C
	codecMu.RLock()
	c, ok := codecs[name]
	codecMu.RUnlock()
	if !ok {
		return zero, fmt.Errorf("dialect %q is not registered", name)
	}
	x, ok := c.(C)
	if !ok {
		return zero, fmt.Errorf("the codec of dialect %q does not implement %T", name, (*C)(nil))
	}
	return x, nil
}

// MustCodec is CodecOf for a codec another one renders or scans through, looked up as its package
// initializes (which imports the codec's package, so it is registered): it panics when the dialect is
// not registered or its codec is not a C.
func MustCodec[C any](name string) C {
	c, err := CodecOf[C](name)
	if err != nil {
		panic(err)
	}
	return c
}

// UsageDecoder is implemented by codecs whose answers carry their usage as one JSON object (the
// objects neutral.Usage.Raw holds): DecodeUsage reads one such object, the function the codec's own
// response and stream decoders read it with, so that an object read on its own (dialect.API.DecodeUsage)
// and the same object read inside an answer give the same usage. mode is the catalog service mode the
// object itself states (Anthropic's service_tier and speed, Gemini's serviceTier), as the decoders set
// the answer's ServiceMode from it; "" where it states none. u is nil where the object holds nothing the
// codec reads as usage; its caller sets u.Raw. Codecs whose bodies carry another
// dialect's usage object as it is (Chat Completions' usage, in the chat-compatible dialects) read it with
// that dialect's (MustCodec[UsageDecoder]).
type UsageDecoder interface {
	DecodeUsage(raw []byte) (u *neutral.Usage, mode string, err error)
}

// UsageCounts is d's DecodeUsage without the mode, as patch specs and scanners take it.
func UsageCounts(d UsageDecoder) func(raw []byte) (*neutral.Usage, error) {
	return func(raw []byte) (*neutral.Usage, error) {
		u, _, err := d.DecodeUsage(raw)
		return u, err
	}
}
