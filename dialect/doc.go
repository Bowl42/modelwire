// Package dialect translates between the wire formats of model APIs (their requests, responses,
// streams, errors and headers) and the neutral form of package neutral, for gateways and agents. It
// translates bytes and headers and never moves them: the caller owns the http.Client (timeouts, retries,
// logging), the routing table and the http.ResponseWriter (when to write the header, when to flush), and
// decides which headers other than a protocol's pass.
//
// # APIs
//
// Every dialect package exports its API values, one per endpoint: anthropic.Messages, chat.Completions
// (dialect/openai/chat), responses.Responses, generatecontent.GenerateContent, images.Generations, ...
// An API is an *API[Req, Resp, E] of its kind (Chat, Images, ImagePrompts, Videos, TokenCounts, Files,
// Batches, Models). Importing dialect/all registers every dialect, which Lookup then finds by its
// catalog name; Names lists them; Dialect is what every API is whatever its kind.
//
// Calling an upstream:
//
//   - Check diagnoses a request (a Snapshot, read for every candidate target without copying it) for
//     the API and the catalog model of WithModel, without encoding it: Checked holds the issues of the
//     dialect's own rules (Encoding) and of the catalog's facts and the caller's capabilities
//     (Compatibility), each with a stable Code, Kind, Scope, Path, Source and the Actions that would
//     resolve it, and the translation Notes. The caller decides; Checked.Apply makes exactly the
//     actions it names, on a copy, atomically and in any order.
//   - NewRequest renders a request for WithBaseURL (the base URL the publisher documents, path
//     included) and the catalog model of WithModel, as an *http.Request whose body is the encoder's
//     buffer (Body and GetBody read the same slice). Sign it with package auth, send it with your
//     client. It renders the request as it is, never changing it: a request the dialect cannot carry
//     as it is (Check's Encoding issues) is refused with an *IssueError listing them; the catalog's
//     facts are not enforced. The notes say how it was translated.
//   - ReadResponse reads a whole answer; ReadStream a stream as a Stream (Next, Event, Raw, Err,
//     Ready, Buffered, Close); ReadImages an image response as it arrives (ImageBody). An error status
//     is a *neutral.Error carrying the status, Meta and Raw (the body as it came; its head, marked
//     RawTruncated, past the bound). Every whole body is read within WithMaxBody (ErrBodyTooLarge past
//     it). DecodeResponse and DecodeError read bodies the caller holds. Meta
//     reads a response's headers: the request id, the retry delay, the rate limits its publisher
//     documents.
//   - Jobs: NewPoll, NewResult, NewCancel, NewList, NewContent render the requests; ReadResponse,
//     ReadCancelled and ReadJobs read the answers.
//
// Serving a caller:
//
//   - Inbound reads a caller's request once (the body sized by Content-Length, bounded by WithMaxBody;
//     or bytes the caller holds, WithBody; or an io.ReaderAt it keeps the body in, WithBodyAt, scanned a
//     window at a time and never held, BodyAt) and scans its top level once: Op, Model, Stream, JobID,
//     Index, Path and Body need no decoding. It never changes the request (Request is it, as it came,
//     for verifying a signature). Credentials lists every credential it carries; Credential picks one
//     by the order WithAuth gives (a documented default without it); StripCredentials removes them all
//     from a header set sent on, and Path leaves them out of the query. SessionCandidates lists every
//     session id it carries, tagged with where it came and whether it names a conversation or a cache
//     affinity, unbounded; Session picks one by a default profile. Betas is the protocol's beta list.
//     Decode gives the neutral request, only to cross dialects or inspect the content. Errors before
//     decoding are *InboundError (404, 405, 400, 413).
//   - ResponseHeader sets the protocol headers of an answer; WriteMeta writes a request id and a retry
//     delay in the dialect's spelling. EncodeResponse, EncodeCancelled and EncodeJobs render whole
//     answers; NewStreamWriter writes a stream event by event (it never flushes); both refuse content
//     their dialect cannot carry (an *IssueError) unless the caller allowed its code
//     (WithResponseLoss). EncodeError renders any error (ErrorOf reads one as a *neutral.Error) with
//     its status.
//
// Forwarding in the same dialect without decoding:
//
//   - ReadRaw reads a stream as a RawStream (NewRawStream from any reader): each wire event (RawEvent,
//     its Frame written as it came) scanned once, on its bytes as they came, into Facts (heartbeat,
//     content, the start of the answer, the start of a reasoning block, usage, the final usage, the
//     error it reports read by the dialect, the model the upstream named, end, every span of its text)
//     and then patched (WithPatch,
//     package patch): a patch never changes what was observed. AddUsage adds the gateway's members to
//     the usage of the event carrying the final usage, in place; Usage and UsageStatus are the stream's
//     usage so far and how complete it is; Ready tells whether the next event is at hand (flush when it
//     is not; flush once more at the end). An EventScanner does the same over events the caller frames
//     itself: Scan returns the event to write, which AddUsage changes. ReportsModel says whether the
//     dialect names the model at all. NewRawWriter writes the events back. An event whose data is not
//     the dialect's JSON is forwarded patched with Facts.Malformed, or dropped where the patch cannot be
//     applied to it (WithForwardMalformed forwards it unpatched); any other that cannot be scanned or
//     patched ends the stream; with WithSkipBadEvents each goes to a report that forwards or drops
//     it (dropped ones counted, Skipped), the stream's usage and facts as they were before it.
//     WithBufferPool lends the reader its buffer and the buffers events are built in, taken back when
//     the stream waits for its upstream and when it gives them up; the shapes a stream remembers come
//     from and go back to the library's pool (EventScanner.Release for a scanner the caller drives).
//   - ReadRawResponse does the same for a whole body (RawResponse: Usage, Model, then the patch;
//     Reasoning, a narrow scan when asked);
//     ScanResponse over a body the caller holds; a 2xx body that is not the dialect's answer (an HTML
//     page, an error object, another dialect's answer) is an error wrapping ErrNotDialectBody, told by
//     the members every answer of the dialect carries in the scan that reads the usage. PatchBody and
//     PatchRequest are what patch.Patch.Body and Request call; JoinURL joins a base URL and Inbound.Path
//     for the upstream.
//   - AssembleRaw reads a RawStream to its end and assembles it into the whole body the dialect answers
//     a call that does not stream with, from the events' bytes as they came, without decoding them:
//     text joined as the escaped JSON text it came as, members the library does not know kept, ids,
//     the model and usage objects the events' own; the stream's patch is then applied to the body, and
//     the RawResponse is what ReadRawResponse makes of a whole answer. NewBodyAssembler does the same
//     over events the caller frames. Assembles says whether the dialect can (Anthropic Messages and
//     Claude on Bedrock's InvokeModel, Bedrock Converse, Chat Completions, Gemini generateContent,
//     Responses; elsewhere errors.ErrUnsupported).
//
// The library diagnoses, the caller decides, the library applies: no request or answer is changed
// unasked. A model's overlay (catalog.Catalog.WithOverlay) and WithCapabilities layer the caller's facts
// over the catalog's; Check reports what they say as issues of ScopeCaller (Source.Ref RefOverlay,
// RefCaller). A required value with nothing to fill it from has no action: the library
// never makes one up.
//
// # Options
//
// Options are typed by where they apply, so a misplaced one does not compile: RequestOption
// (NewRequest and the job requests), CheckOption (Check), ResponseOption (EncodeResponse,
// NewStreamWriter, ResponseHeader), ReadOption (the reading of answers: ReadResponse, ReadRaw, ...),
// InboundOption (Inbound). EncodeOption is both a RequestOption and a CheckOption; ModelOption
// (WithModel) is also a ResponseOption; BodyOption (WithMaxBody) is both an InboundOption and a
// ReadOption.
//
// # Streams
//
// Streams are pulled, never pushed: no goroutine, no channel, no callback. A stream ends at its
// dialect's terminal event with Err nil; input cut before it makes Err wrap ErrTruncated (and
// io.ErrUnexpectedEOF); an error event or status is a *neutral.Error, the upstream's own and not
// sanitised (what a caller sees of it is the gateway's choice). A Stream ends at an error event, after
// yielding it; a RawStream yields it (Facts.Error) and reads on while the upstream sends more, and Err
// reports it once the stream ends.
package dialect
