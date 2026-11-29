package livetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect"
	_ "github.com/Bowl42/modelwire/dialect/all"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/openrouter"
	"github.com/Bowl42/modelwire/pricing"
)

var update = flag.Bool("update", false, "write redacted request and response samples under samples/ (gitignored)")

// Time limits of one check.
const (
	chatTimeout  = 3 * time.Minute
	audioTimeout = 5 * time.Minute
	imageTimeout = 10 * time.Minute
	videoTimeout = 30 * time.Minute
	snippetBytes = 800
)

// row is one line of the summary table.
type row struct {
	target, region, model, check, result, note string
}

var (
	rowsMu sync.Mutex
	rows   []row
)

func TestMain(m *testing.M) {
	flag.Parse()
	code := m.Run()
	summary(os.Stdout)
	os.Exit(code)
}

func summary(w io.Writer) {
	rowsMu.Lock()
	defer rowsMu.Unlock()
	if len(rows) == 0 {
		return
	}
	order := map[string]int{"-": 0, "basic": 1, "stream": 2, "tool": 3, "thinking": 4, "image": 5, "video": 6, "speech": 7,
		"speech_stream": 8, "capture": 9, "transcription": 10, "transcription_stream": 11, "embedding": 12}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].target != rows[j].target {
			return rows[i].target < rows[j].target
		}
		return order[rows[i].check] < order[rows[j].check]
	})
	counts := map[string]int{}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TARGET\tREGION\tMODEL\tCHECK\tRESULT\tNOTE")
	for _, r := range rows {
		counts[r.result]++
		note := strings.Join(strings.Fields(r.note), " ")
		if len(note) > 140 {
			note = note[:140] + "..."
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.target, r.region, r.model, r.check, r.result, note)
	}
	tw.Flush()
	fmt.Fprintf(w, "live: %d ok, %d skip, %d fail\n", counts["ok"], counts["skip"], counts["fail"])
}

// probe is one check of one target: it records its row when it ends, with the first failure or the skip
// reason as the note, else what it saw.
type probe struct {
	*testing.T
	tg    Target
	model string
	check string
	note  string
	fails []string
	// body is the raw answer the checks read, shown with their failures.
	body []byte
}

func newProbe(t *testing.T, tg Target, model, check string) *probe {
	p := &probe{T: t, tg: tg, model: model, check: check}
	t.Cleanup(func() {
		res := "ok"
		switch {
		case t.Failed():
			res = "fail"
			if len(p.fails) > 0 {
				p.note = p.fails[0]
			}
		case t.Skipped():
			res = "skip"
		}
		rowsMu.Lock()
		rows = append(rows, row{target: tg.Name(), region: tg.Region, model: model, check: check, result: res, note: p.note})
		rowsMu.Unlock()
	})
	return p
}

func (p *probe) skipf(format string, args ...any) {
	p.Helper()
	p.note = fmt.Sprintf(format, args...)
	p.SkipNow()
}

// gapf records what the catalog legitimately leaves unstated (a counting rule no page gives, a meter the
// answer reports that no price covers): logged and kept as the row's note, never a failure. Failures are
// for mismatches: the wire contradicting the catalog, a count that cannot be read, an output that fails
// its checks.
func (p *probe) gapf(format string, args ...any) {
	p.Helper()
	msg := fmt.Sprintf(format, args...)
	p.Logf("catalog gap: %s", msg)
	if p.note == "" {
		p.note = msg
	}
}

// failf records a mismatch; body is the raw response it was read from, shown as a snippet.
func (p *probe) failf(body []byte, format string, args ...any) {
	p.Helper()
	msg := fmt.Sprintf(format, args...)
	p.fails = append(p.fails, msg)
	if len(body) > 0 {
		p.Errorf("%s\nresponse body: %s", msg, snippet(body))
	} else {
		p.Errorf("%s", msg)
	}
}

// failErr records a failed call: the error status the answer came with (the dialect's reading of it,
// a *neutral.Error) and its body, or the body a response that did not decode came with.
func (p *probe) failErr(what string, c *call, err error) {
	p.Helper()
	var body []byte
	if c != nil {
		body = c.body
	}
	var ne *neutral.Error
	if errors.As(err, &ne) && ne.Status != 0 {
		p.failf(body, "%s: HTTP %d: %v", what, ne.Status, ne)
		return
	}
	p.failf(body, "%s: %v", what, err)
}

func snippet(b []byte) string {
	if !utf8.Valid(b) {
		return fmt.Sprintf("<%d bytes, not UTF-8>", len(b))
	}
	s := string(b)
	if len(s) > snippetBytes {
		s = s[:snippetBytes] + "..."
	}
	return s
}

// TestLive sends every target but the transcription ones, which TestLiveTranscription sends after it
// (tests run in the order of the file), with the audio the speech targets made.
func TestLive(t *testing.T) {
	liveTargets(t, func(k Kind) bool { return k != Transcription })
}

// TestLiveTranscription sends the transcription targets, each the audio of a speech probe of the run in
// a format its model takes (PickFixture). -run 'TestLive/...' matches it too.
func TestLiveTranscription(t *testing.T) {
	liveTargets(t, func(k Kind) bool { return k == Transcription })
}

func liveTargets(t *testing.T, kinds func(Kind) bool) {
	if os.Getenv(EnvLive) != "1" {
		t.Skipf("set %s=1 to send live requests (credentials: see the package doc)", EnvLive)
	}
	if testing.Short() {
		t.Skip("live requests are not sent with -short")
	}
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	extra := openRouterOffers(t, cat)
	for _, tg := range Targets(cat, os.Getenv) {
		if !kinds(tg.Kind) {
			continue
		}
		t.Run(tg.Name(), func(t *testing.T) {
			t.Parallel()
			runTarget(t, cat, tg, extra)
		})
	}
}

// openRouterOffers reads OpenRouter's models API, whose catalog the repository does not copy, when the
// run has an OpenRouter key.
func openRouterOffers(t *testing.T, cat *catalog.Catalog) []*catalog.Offer {
	p, ok := cat.Provider(openrouter.Key)
	if !ok || len(p.Sites) == 0 || os.Getenv(KeyVar(p, &p.Sites[0])) == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ms, err := openrouter.Fetch(ctx, &http.Client{Timeout: time.Minute}, openrouter.ModelsAllURL)
	if err != nil {
		t.Errorf("reading OpenRouter's models API: %v", err)
		return nil
	}
	offers, err := openrouter.Offers(cat, ms)
	if err != nil {
		t.Errorf("mapping OpenRouter's models: %v", err)
	}
	return offers
}

func runTarget(t *testing.T, cat *catalog.Catalog, tg Target, extra []*catalog.Offer) {
	whole := func(format string, args ...any) {
		newProbe(t, tg, "", "-").skipf(format, args...)
	}
	if tg.Off != "" {
		whole("%s", tg.Off)
	}
	if (tg.Kind == Image || tg.Kind == Video) && os.Getenv(EnvMedia) != "1" {
		whole("%s requests cost more: set %s=1", tg.Kind, EnvMedia)
	}
	acc, missing, err := Resolve(tg, os.Getenv)
	if err != nil {
		p := newProbe(t, tg, "", "-")
		p.failf(nil, "credentials: %v", err)
		return
	}
	if len(missing) > 0 {
		whole("set %s", strings.Join(missing, " or "))
	}
	cands, rej, err := Candidates(cat, tg, extra, time.Now())
	if err != nil {
		newProbe(t, tg, "", "-").failf(nil, "selecting a model: %v", err)
		return
	}
	if len(cands) == 0 {
		whole("no catalog model to send (%s)", rej)
	}
	c, note := PickModel(tg, cands, os.Getenv)
	if note != "" {
		t.Log(note)
	}
	t.Logf("model %s (%s), probe cost %s, auth %s", c.ID, c.Model.ID, c.Cost, acc.Kind)
	newRunner(tg, c, acc, nil).run(t)
}

// newRunner makes the runner of a target's candidate; transport nil is http.DefaultTransport. Probes
// take every issue's first action but a limit filled in (dialect.FirstActions): what the upstream does
// with the request so fixed is what they check, and the issues are logged (a probe that must not be
// changed checks them itself).
func newRunner(tg Target, c Candidate, acc Access, transport http.RoundTripper) *runner {
	target := []dialect.EncodeOption{dialect.WithModel(c.Model), dialect.WithRegion(tg.Region), dialect.WithSite(tg.Site.Key, tg.Endpoint.Key)}
	r := &runner{tg: tg, c: c, acc: acc, http: &http.Client{Timeout: videoTimeout, Transport: transport},
		opts: []dialect.RequestOption{dialect.WithBaseURL(acc.BaseURL)}}
	for _, o := range target {
		r.opts = append(r.opts, o)
		r.check = append(r.check, o)
	}
	return r
}

// fix checks a request for the runner's target and takes the first action of every issue that has one,
// but a limit filled in, which a probe sets itself.
func fix[Req, Resp, E any](r *runner, a *dialect.API[Req, Resp, E], req *Req) (*Req, []dialect.Issue, error) {
	c, err := a.Check(dialect.NewSnapshot(req), r.check...)
	if err != nil {
		return nil, nil, err
	}
	var take []dialect.Issue
	for _, is := range c.Issues() {
		if len(is.Actions) > 0 && is.Actions[0].Impact != dialect.ImpactInsertsLimit {
			take = append(take, is)
		}
	}
	fixed, err := c.Apply(dialect.FirstActions(take)...)
	return fixed, c.Issues(), err
}

// call is one request sent and its answer as it came, for samples and failure reports.
type call struct {
	method, path string
	reqBody      []byte
	status       int
	header       http.Header
	body         []byte
	events       []dialect.RawEvent
}

// send signs a request, sends it and reads the whole answer into c; the answer's body is put back for
// the API to read. ok is false after recording a transport failure.
func (r *runner) exchange(p *probe, hr *http.Request) (*http.Response, *call, bool) {
	p.Helper()
	c := &call{method: hr.Method, path: strings.TrimPrefix(hr.URL.String(), strings.TrimRight(r.acc.BaseURL, "/"))}
	if hr.GetBody != nil {
		if rc, err := hr.GetBody(); err == nil {
			c.reqBody, _ = io.ReadAll(rc)
		}
	}
	if r.acc.Auth != nil {
		if err := r.acc.Auth.Sign(hr); err != nil {
			p.failf(nil, "signing: %v", err)
			return nil, c, false
		}
	}
	resp, err := r.http.Do(hr)
	if err != nil {
		p.failf(nil, "%s %s: %v", hr.Method, c.path, err)
		return nil, c, false
	}
	c.status, c.header = resp.StatusCode, resp.Header
	return resp, c, true
}

// whole reads an answer's body into c and puts it back for the API to read.
func whole(resp *http.Response, c *call) {
	c.body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(c.body))
	resp.ContentLength = int64(len(c.body))
}

// do sends a request of an API and reads the whole answer.
func do[Req, Resp, E any](ctx context.Context, r *runner, p *probe, a *dialect.API[Req, Resp, E], req *Req) (*Resp, *call, []dialect.Issue, error) {
	p.Helper()
	fixed, issues, err := fix(r, a, req)
	if err != nil {
		return nil, nil, issues, err
	}
	out, c, err := sendFixed(ctx, r, p, a, fixed)
	return out, c, issues, err
}

// sendFixed sends a request already checked and reads the whole answer.
func sendFixed[Req, Resp, E any](ctx context.Context, r *runner, p *probe, a *dialect.API[Req, Resp, E], fixed *Req) (*Resp, *call, error) {
	p.Helper()
	hr, _, err := a.NewRequest(ctx, fixed, r.opts...)
	if err != nil {
		return nil, nil, err
	}
	resp, c, ok := r.exchange(p, hr)
	if !ok {
		return nil, c, errSent
	}
	whole(resp, c)
	out, err := a.ReadResponse(resp)
	return out, c, err
}

// errSent is the error of a call whose failure was recorded already.
var errSent = errors.New("the call failed")

// poll reads a job's state until next says to stop: after each poll, next gets the poll's number (from 1)
// and the job, and returns how long to wait before the next poll, or false to return this one.
func poll[Req, Resp, E any](ctx context.Context, r *runner, p *probe, a *dialect.API[Req, Resp, E], id string,
	next func(n int, job *Resp) (time.Duration, bool)) (*Resp, *call, error) {
	p.Helper()
	for n := 1; ; n++ {
		hr, err := a.NewPoll(ctx, id, r.opts...)
		if err != nil {
			return nil, nil, err
		}
		resp, c, ok := r.exchange(p, hr)
		if !ok {
			return nil, c, errSent
		}
		whole(resp, c)
		job, err := a.ReadResponse(resp)
		if err != nil {
			return nil, c, err
		}
		wait, again := next(n, job)
		if !again {
			return job, c, nil
		}
		select {
		case <-ctx.Done():
			return job, c, fmt.Errorf("polling job %s: %w", id, ctx.Err())
		case <-time.After(wait):
		}
	}
}

func (r *runner) run(t *testing.T) {
	switch r.tg.Kind {
	case Chat:
		r.chat(t)
	case Image:
		t.Run("image", r.image)
	case Video:
		t.Run("video", r.video)
	case Speech:
		t.Run("speech", r.speech)
		t.Run("speech_stream", r.speechStream)
		if cp, ok := CaptureFor(r.tg); ok {
			t.Run("capture", func(t *testing.T) { r.capture(t, cp) })
		}
	case Transcription:
		t.Run("transcription", r.transcription)
		t.Run("transcription_stream", r.transcriptionStream)
	case Embedding:
		t.Run("embedding", r.embedding)
	}
}

// runner sends a target's checks with its chosen candidate.
type runner struct {
	tg    Target
	c     Candidate
	acc   Access
	http  *http.Client
	opts  []dialect.RequestOption
	check []dialect.CheckOption
	// contextID is the stored context chat requests continue, on dialects whose plain request stores one
	// (a response with an id, no parts and no stop reason: Ark's context API).
	contextID string
}

func (r *runner) probe(t *testing.T, check string) *probe { return newProbe(t, r.tg, r.c.ID, check) }

func (r *runner) attrs() catalog.Attrs { return Attrs(r.tg, r.c) }

func (r *runner) chat(t *testing.T) {
	codec, err := dialect.Lookup[*dialect.Chat](r.tg.Dialect)
	if err != nil {
		r.probe(t, "-").failf(nil, "%v", err)
		return
	}
	t.Run("basic", func(t *testing.T) {
		p := r.probe(t, "basic")
		resp := r.send(p, codec, Basic(r.c.ID, false), "basic")
		if resp == nil {
			return
		}
		if len(resp.Parts) == 0 && resp.StopReason == "" && resp.ID != "" {
			r.contextID = resp.ID
			p.Logf("the request stored context %s; chatting on it", resp.ID)
			if resp = r.send(p, codec, Basic(r.c.ID, false), "basic_on_context"); resp == nil {
				return
			}
		}
		r.checkAnswer(p, resp, nil, false)
	})
	t.Run("stream", func(t *testing.T) { r.stream(t, codec) })
	t.Run("tool", func(t *testing.T) { r.tool(t, codec) })
	t.Run("thinking", func(t *testing.T) { r.thinking(t, codec) })
}

// send sends a chat request without a stream and returns the decoded answer, polling a job to its end
// where the API answers with one; nil after recording a failure.
func (r *runner) send(p *probe, codec *dialect.Chat, req *neutral.Request, sample string) *neutral.Response {
	p.Helper()
	if r.contextID != "" {
		req.PreviousResponseID = r.contextID
	}
	ctx, cancel := context.WithTimeout(context.Background(), chatTimeout)
	defer cancel()
	if req.Stream {
		p.failf(nil, "the request asks for a stream")
		return nil
	}
	resp, c, issues, err := do(ctx, r, p, codec, req)
	r.logIssues(p, issues)
	r.save(p, sample, c)
	if err != nil {
		if err != errSent {
			p.failErr("request", c, err)
		}
		return nil
	}
	body := c.body
	if resp.Job != nil && !terminal(resp.Job.Status) {
		x, pc, err := poll(ctx, r, p, codec, resp.Job.ID, func(n int, x *neutral.Response) (time.Duration, bool) {
			return 3 * time.Second, x.Job != nil && !terminal(x.Job.Status)
		})
		if errors.Is(err, errors.ErrUnsupported) {
			p.failf(body, "the answer is a job (%s) but the codec cannot poll it", resp.Job.Status)
			return nil
		}
		r.save(p, sample+"_poll", pc)
		if err != nil {
			if err != errSent {
				p.failErr("polling job "+resp.Job.ID, pc, err)
			}
			return nil
		}
		resp, body = x, pc.body
		if resp.Job != nil && resp.Job.Status != neutral.JobCompleted {
			p.failf(body, "job ended %s (%s): %v", resp.Job.Status, resp.Job.Detail, resp.Job.Error)
			return nil
		}
	}
	p.body = body
	return resp
}

func terminal(s neutral.JobStatus) bool {
	switch s {
	case neutral.JobCompleted, neutral.JobFailed, neutral.JobCancelled, neutral.JobExpired:
		return true
	}
	return false
}

func (r *runner) logIssues(p *probe, ws []dialect.Issue) {
	for _, w := range ws {
		p.Logf("check: %s (%s %s)", w, w.Kind, w.Code)
	}
}

// checkAnswer checks a chat answer: a stop reason the probe allows (the end of the turn, the output
// limit, or a tool call where want says so), text unless it stopped for a tool or the limit, usage with
// input and output tokens, and a catalog price for that usage.
func (r *runner) checkAnswer(p *probe, resp *neutral.Response, want []neutral.StopReason, needText bool) {
	p.Helper()
	body := p.body
	if want == nil {
		want = []neutral.StopReason{neutral.StopEnd, neutral.StopMaxTokens}
		needText = true
	}
	okStop := false
	for _, w := range want {
		okStop = okStop || resp.StopReason == w
	}
	if !okStop {
		p.failf(body, "stop reason %q (wire %q), want one of %v", resp.StopReason, resp.StopDetail, want)
	}
	if needText && resp.StopReason != neutral.StopMaxTokens && text(resp) == "" {
		p.failf(body, "no text in the answer (%d parts)", len(resp.Parts))
	}
	u := resp.Usage
	if u == nil {
		p.failf(body, "no usage")
		return
	}
	if u.InputTokens <= 0 || u.OutputTokens <= 0 {
		p.failf(body, "usage counts %d input and %d output tokens", u.InputTokens, u.OutputTokens)
	}
	a := r.attrs()
	a.Numbers["input_tokens"], a.Numbers["output_tokens"] = big.NewRat(int64(u.InputTokens), 1), big.NewRat(int64(u.OutputTokens), 1)
	sum, unpriced, plans, err := Charge(r.c.Model, a, map[string]float64{"text_in": float64(u.InputTokens), "text_out": float64(u.OutputTokens)})
	switch {
	case plans != nil:
		costs := "plan " + strings.Join(plans, "|")
		p.note = fmt.Sprintf("stop=%s in=%d out=%d reasoning=%d cost=%s", resp.StopReason, u.InputTokens, u.OutputTokens,
			u.ReasoningTokens, costs)
		return
	case err != nil:
		p.failf(nil, "catalog price: %v", err)
	case len(unpriced) > 0:
		p.failf(nil, "the catalog prices no %s for %s at %s", strings.Join(unpriced, ", "), r.c.Model.ID, describe(a))
	case len(sum) == 0:
		p.failf(nil, "the catalog prices text_in and text_out of %s in no common currency at %s", r.c.Model.ID, describe(a))
	}
	var costs []string
	for cur, v := range sum {
		costs = append(costs, cur+" "+trimRat(v))
	}
	sort.Strings(costs)
	p.note = fmt.Sprintf("stop=%s in=%d out=%d reasoning=%d cost=%s", resp.StopReason, u.InputTokens, u.OutputTokens,
		u.ReasoningTokens, strings.Join(costs, "/"))
	if u.Cost != nil {
		p.note += " reported=" + u.Cost.Currency + " " + u.Cost.Amount
	}
}

func describe(a catalog.Attrs) string {
	keys := make([]string, 0, len(a.Strings))
	for k := range a.Strings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		out = append(out, k+"="+a.Strings[k])
	}
	return strings.Join(out, " ")
}

func text(resp *neutral.Response) string {
	var b strings.Builder
	for _, p := range resp.Parts {
		if p.Type == neutral.PartText {
			b.WriteString(p.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

func (r *runner) stream(t *testing.T, codec *dialect.Chat) {
	p := r.probe(t, "stream")
	if !codec.Streams() {
		p.skipf("the codec has no stream")
	}
	if d := r.c.Model.Delivery; d != nil && d.Streaming != nil && !*d.Streaming {
		p.skipf("the catalog says the model does not stream")
	}
	req := Basic(r.c.ID, true)
	if r.contextID != "" {
		req.PreviousResponseID = r.contextID
	}
	ctx, cancel := context.WithTimeout(context.Background(), chatTimeout)
	defer cancel()
	fixed, issues, err := fix(r, codec, req)
	r.logIssues(p, issues)
	if err != nil {
		p.failErr("stream request", nil, err)
		return
	}
	hr, _, err := codec.NewRequest(ctx, fixed, r.opts...)
	if err != nil {
		p.failErr("stream request", nil, err)
		return
	}
	resp, c, ok := r.exchange(p, hr)
	if !ok {
		return
	}
	if resp.StatusCode/100 != 2 {
		whole(resp, c)
	}
	ev := codec.ReadStream(resp)
	defer ev.Close()
	var acc neutral.Accumulator
	var raw []dialect.RawEvent
	tail := func() []byte {
		var b bytes.Buffer
		from := len(raw) - 5
		if from < 0 {
			from = 0
		}
		for _, e := range raw[from:] {
			fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", e.Name, e.Data)
		}
		return b.Bytes()
	}
	ended, n := false, 0
	for ev.Next() {
		e := ev.Event()
		if x := ev.Raw(); x.Name != "" || len(x.Data) > 0 {
			x.Data = append([]byte(nil), x.Data...)
			raw = append(raw, x)
		}
		n++
		if e.Type == neutral.EventError {
			p.failf(tail(), "error event: %v", e.Error)
		}
		ended = ended || e.Type == neutral.EventEnd
		if err := acc.Add(e); err != nil {
			p.failf(tail(), "event %d does not accumulate: %v", n, err)
		}
	}
	c.events = raw
	if err := ev.Err(); err != nil {
		var ne *neutral.Error
		switch {
		case errors.Is(err, dialect.ErrTruncated):
			p.failf(tail(), "stream truncated after %d events: %v", n, err)
		case errors.As(err, &ne) && n == 0:
			p.failErr("stream request", c, err)
		case ne == nil:
			p.failf(tail(), "stream: %v", err)
		}
		r.save(p, "stream", c)
		if ne == nil || n == 0 {
			return
		}
	}
	r.save(p, "stream", c)
	if !ended {
		p.failf(tail(), "the stream ended without an end event (%d events)", n)
	}
	answer, serr := acc.Response()
	if serr != nil {
		p.failf(tail(), "stream error: %v", serr)
		return
	}
	p.body = tail()
	r.checkAnswer(p, answer, nil, true)
	p.note = fmt.Sprintf("%d events, %s", n, p.note)
}

func (r *runner) tool(t *testing.T, codec *dialect.Chat) {
	p := r.probe(t, "tool")
	choice, ok, why := ToolPlan(r.c.Model)
	if !ok {
		p.skipf("%s", why)
	}
	first := ToolCall(r.c.ID, choice)
	resp := r.send(p, codec, first, "tool_call")
	if resp == nil {
		return
	}
	var calls int
	for _, x := range resp.Parts {
		if x.Type != neutral.PartToolCall || x.ToolCall == nil {
			continue
		}
		calls++
		if x.ToolCall.Name != ToolName {
			p.failf(p.body, "tool call names %q, want %q", x.ToolCall.Name, ToolName)
		}
		if !json.Valid(x.ToolCall.Arguments) {
			p.failf(p.body, "tool call arguments are not JSON: %q", x.ToolCall.Arguments)
		}
	}
	if calls == 0 {
		p.failf(p.body, "no tool call (tool choice %s, stop reason %q)", choice, resp.StopReason)
		return
	}
	r.checkAnswer(p, resp, []neutral.StopReason{neutral.StopToolCall}, false)
	final := r.send(p, codec, ToolAnswer(first, resp), "tool_result")
	if final == nil {
		return
	}
	r.checkAnswer(p, final, nil, true)
	p.note = fmt.Sprintf("%d call(s); %s", calls, p.note)
}

func (r *runner) thinking(t *testing.T, codec *dialect.Chat) {
	p := r.probe(t, "thinking")
	th, ok := ThinkingPlan(r.c.Model)
	if !ok {
		p.skipf("the catalog states no thinking mode or level that thinks")
	}
	req := ThinkingRequest(r.c.ID, th)
	if r.contextID != "" {
		req.PreviousResponseID = r.contextID
	}
	ctx, cancel := context.WithTimeout(context.Background(), chatTimeout)
	defer cancel()
	resp, c, issues, err := do(ctx, r, p, codec, req)
	r.logIssues(p, issues)
	r.save(p, "thinking", c)
	for _, w := range issues {
		if strings.HasPrefix(w.Path, "thinking") {
			p.failf(nil, "the check found issues with thinking settings the catalog offers (mode %q level %q): %s",
				th.Settings.Mode, th.Settings.Level, w)
		}
	}
	if err != nil {
		if err != errSent {
			p.failErr("thinking request", c, err)
		}
		return
	}
	p.body = c.body
	r.checkAnswer(p, resp, nil, true)
	shown := false
	for _, x := range resp.Parts {
		shown = shown || x.Type == neutral.PartReasoning
	}
	if th.MustShow && !shown && (resp.Usage == nil || resp.Usage.ReasoningTokens == 0) {
		p.failf(p.body, "mode %q always thinks, but the answer has no reasoning part and no reasoning tokens", th.Settings.Mode)
	}
	p.note = fmt.Sprintf("mode=%q level=%q shown=%v; %s", th.Settings.Mode, th.Settings.Level, shown, p.note)
}

// mediaInput returns the image URL an input needs where the catalog takes images only by URL, or skips.
func (r *runner) mediaInput(p *probe, plan MediaPlan) string {
	url := os.Getenv(EnvImageURL)
	if plan.Input != "" && plan.InputURLOnly && url == "" {
		p.skipf("the model takes input images by URL only: set %s", EnvImageURL)
	}
	return url
}

// checkPrice checks that the catalog prices the plan's meter at the target.
func (r *runner) checkPrice(p *probe) {
	switch {
	case r.c.Cost.Err != nil:
		p.failf(nil, "catalog price of %s: %v", r.c.Model.ID, r.c.Cost.Err)
	case r.c.Cost.Amount == nil && r.c.Cost.Plans == nil:
		p.failf(nil, "the catalog prices none of %s for %s at %s", r.c.Cost.Meter, r.c.Model.ID,
			describe(r.c.Media.Attrs(r.c.Model, r.attrs())))
	}
}

func (r *runner) image(t *testing.T) {
	p := r.probe(t, "image")
	plan := *r.c.Media
	codec, err := dialect.Lookup[*dialect.Images](r.tg.Dialect)
	if err != nil {
		p.failf(nil, "%v", err)
		return
	}
	req := ImageRequest(r.c.ID, plan, r.mediaInput(p, plan))
	ctx, cancel := context.WithTimeout(context.Background(), imageTimeout)
	defer cancel()
	resp, c, issues, err := do(ctx, r, p, codec, req)
	r.logIssues(p, issues)
	r.save(p, "image", c)
	if err != nil {
		if err != errSent {
			p.failErr("image request", c, err)
		}
		return
	}
	body := c.body
	if resp.Job != nil && !terminal(resp.Job.Status) {
		x, pc, err := poll(ctx, r, p, codec, resp.Job.ID, func(n int, x *neutral.ImageResponse) (time.Duration, bool) {
			return 5 * time.Second, x.Job != nil && !terminal(x.Job.Status)
		})
		if errors.Is(err, errors.ErrUnsupported) {
			p.failf(body, "the answer is a job (%s) but the codec cannot poll it", resp.Job.Status)
			return
		}
		r.save(p, "image_poll", pc)
		if err != nil {
			if err != errSent {
				p.failErr("polling job "+resp.Job.ID, pc, err)
			}
			return
		}
		resp, body = x, pc.body
	}
	if resp.Job != nil && resp.Job.Status != "" && resp.Job.Status != neutral.JobCompleted {
		p.failf(body, "job ended %s (%s): %v", resp.Job.Status, resp.Job.Detail, resp.Job.Error)
		return
	}
	if len(resp.Images) == 0 {
		p.failf(body, "no image in the answer")
	}
	for i, im := range resp.Images {
		if len(im.Media.Data) == 0 && im.Media.URL == "" && im.Media.FileID == "" {
			p.failf(body, "image %d has neither data nor a URL", i)
		}
	}
	r.checkPrice(p)
	p.note = fmt.Sprintf("%d image(s), %s, probe %s", len(resp.Images), plan, r.c.Cost)
}

func (r *runner) video(t *testing.T) {
	p := r.probe(t, "video")
	plan := *r.c.Media
	codec, err := dialect.Lookup[*dialect.Videos](r.tg.Dialect)
	if err != nil {
		p.failf(nil, "%v", err)
		return
	}
	req := VideoRequest(r.c.ID, plan, r.mediaInput(p, plan))
	if r.acc.Kind == "aws_sigv4" {
		out := os.Getenv(EnvAWSS3Output)
		if out == "" {
			p.skipf("video jobs signed with AWS credentials write to S3: set %s", EnvAWSS3Output)
		}
		req.Output = &neutral.Media{URL: out}
	}
	ctx, cancel := context.WithTimeout(context.Background(), videoTimeout)
	defer cancel()
	job, c, issues, err := do(ctx, r, p, codec, req)
	r.logIssues(p, issues)
	r.save(p, "video", c)
	if err != nil {
		if err != errSent {
			p.failErr("video request", c, err)
		}
		return
	}
	if job.ID == "" {
		p.failf(c.body, "the answer names no job id")
		return
	}
	job, pc, err := poll(ctx, r, p, codec, job.ID, func(n int, x *neutral.VideoJob) (time.Duration, bool) {
		return 10 * time.Second, !terminal(x.Status)
	})
	r.save(p, "video_poll", pc)
	if err != nil {
		if errors.Is(err, errors.ErrUnsupported) {
			p.failf(nil, "the video codec cannot poll its jobs")
		} else if err != errSent {
			p.failErr("polling job", pc, err)
		}
		return
	}
	body := pc.body
	if job.Status != neutral.JobCompleted {
		p.failf(body, "job ended %q (%s): %v", job.Status, job.Detail, job.Error)
		return
	}
	switch {
	case len(job.Videos) > 0:
		for i, v := range job.Videos {
			if len(v.Media.Data) == 0 && v.Media.URL == "" && v.Media.FileID == "" {
				p.failf(body, "video %d has neither data nor a URL", i)
			}
		}
	default:
		hr, err := codec.NewContent(ctx, job.ID, 0, r.opts...)
		if errors.Is(err, errors.ErrUnsupported) {
			p.failf(body, "the completed job carries no video")
			break
		}
		if err != nil {
			p.failErr("downloading the video", nil, err)
			break
		}
		resp, cc, ok := r.exchange(p, hr)
		if !ok {
			break
		}
		if resp.StatusCode/100 != 2 {
			whole(resp, cc)
			p.failErr("downloading the video", cc, codec.ReadError(resp))
			break
		}
		head := make([]byte, 64)
		k, _ := io.ReadFull(resp.Body, head)
		resp.Body.Close()
		if k == 0 {
			p.failf(nil, "the job's content is empty")
		}
	}
	r.checkPrice(p)
	p.note = fmt.Sprintf("%d video(s), %s, probe %s", len(job.Videos), plan, r.c.Cost)
}

// save writes a request and its response under samples/ with -update: the request path and body, the
// response status, headers (cookies dropped) and body, or a stream's raw events; every credential and
// account value replaced by REDACTED.
func (r *runner) save(p *probe, name string, c *call) {
	if !*update || c == nil {
		return
	}
	doc := map[string]any{"target": r.tg.Name(), "region": r.tg.Region, "model": r.c.ID}
	doc["request"] = map[string]any{"method": c.method, "path": c.path, "body": jsonOrString(c.reqBody)}
	if c.status != 0 {
		hs := map[string]string{}
		for k, v := range c.header {
			if !strings.EqualFold(k, "set-cookie") {
				hs[k] = strings.Join(v, ", ")
			}
		}
		out := map[string]any{"status": c.status, "headers": hs}
		if c.events != nil {
			var es []map[string]any
			for _, e := range c.events {
				es = append(es, map[string]any{"event": e.Name, "data": jsonOrString(e.Data)})
			}
			out["events"] = es
		} else {
			out["body"] = jsonOrString(c.body)
		}
		doc["response"] = out
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		p.Logf("sample %s: %v", name, err)
		return
	}
	b = r.redact(b)
	dir := filepath.Join("samples", r.tg.Provider.Key, r.tg.Site.Key, r.tg.Endpoint.Key, r.tg.Dialect)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		p.Logf("sample %s: %v", name, err)
		return
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), append(b, '\n'), 0o644); err != nil {
		p.Logf("sample %s: %v", name, err)
	}
}

// jsonOrString is a body as a sample shows it: JSON as it is, text as a string, binary (audio, a
// multipart body carrying audio) as its length.
func jsonOrString(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	if json.Valid(b) {
		return json.RawMessage(b)
	}
	if !utf8.Valid(b) {
		return fmt.Sprintf("<%d bytes, not UTF-8>", len(b))
	}
	return string(b)
}

// ---------------------------------------------------------------- speech, transcription, embeddings

// fixtures are the audio the speech probes of the run made, which the transcription probes send back.
var fixtures struct {
	sync.Mutex
	list []Fixture
}

func addFixture(f Fixture) {
	fixtures.Lock()
	fixtures.list = append(fixtures.list, f)
	fixtures.Unlock()
}

func fixtureList() []Fixture {
	fixtures.Lock()
	defer fixtures.Unlock()
	return append([]Fixture(nil), fixtures.list...)
}

// rawLog keeps a stream's raw events for samples and failure reports, each event's data cut at
// rawEventBytes (audio events are large).
type rawLog struct{ events []dialect.RawEvent }

const rawEventBytes = 2048

func (l *rawLog) add(x dialect.RawEvent) {
	if x.Name == "" && len(x.Data) == 0 {
		return
	}
	d := x.Data
	if len(d) > rawEventBytes {
		d = d[:rawEventBytes]
	}
	x.Data = append([]byte(nil), d...)
	l.events = append(l.events, x)
}

// tail is the last raw events, as a failure shows them.
func (l *rawLog) tail() []byte {
	var b bytes.Buffer
	for _, e := range l.events[max(0, len(l.events)-5):] {
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", e.Name, e.Data)
	}
	return b.Bytes()
}

// streamFailed records a stream's read error and says whether the probe stops: a truncated stream or a
// failure reading it after events is a mismatch; an error status before any event is the call's failure.
func streamFailed(p *probe, c *call, err error, n int, tail []byte) (stop bool) {
	p.Helper()
	var ne *neutral.Error
	switch {
	case errors.Is(err, dialect.ErrTruncated):
		p.failf(tail, "stream truncated after %d events: %v", n, err)
	case errors.As(err, &ne) && n == 0:
		p.failErr("stream request", c, err)
	case ne == nil:
		p.failf(tail, "stream: %v", err)
	}
	return ne == nil || n == 0
}

// awaitJob polls a job answer to its end where the answer is one that has not ended; ok is false after
// recording a failure (a job the codec cannot poll, a job that did not complete).
func awaitJob[Req, Resp, E any](ctx context.Context, r *runner, p *probe, a *dialect.API[Req, Resp, E], resp *Resp, body []byte,
	sample string, job func(*Resp) *neutral.Job) (*Resp, []byte, bool) {
	p.Helper()
	j := job(resp)
	if j == nil {
		return resp, body, true
	}
	if !terminal(j.Status) {
		x, pc, err := poll(ctx, r, p, a, j.ID, func(n int, x *Resp) (time.Duration, bool) {
			return 3 * time.Second, job(x) != nil && !terminal(job(x).Status)
		})
		if errors.Is(err, errors.ErrUnsupported) {
			p.failf(body, "the answer is a job (%s) but the codec cannot poll it", j.Status)
			return nil, nil, false
		}
		r.save(p, sample+"_poll", pc)
		if err != nil {
			if err != errSent {
				p.failErr("polling job "+j.ID, pc, err)
			}
			return nil, nil, false
		}
		resp, body = x, pc.body
	}
	if j = job(resp); j != nil && j.Status != "" && j.Status != neutral.JobCompleted {
		p.failf(body, "job ended %s (%s): %v", j.Status, j.Detail, j.Error)
		return nil, nil, false
	}
	return resp, body, true
}

// download fetches a result a job's answer links to (a signed URL: sent without credentials); nil after
// recording a failure.
func (r *runner) download(ctx context.Context, p *probe, url string) (*http.Response, []byte) {
	p.Helper()
	hr, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		p.failf(nil, "downloading the result: %v", err)
		return nil, nil
	}
	resp, err := r.http.Do(hr)
	if err != nil {
		p.failf(nil, "downloading the result: %v", err)
		return nil, nil
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode/100 != 2 {
		p.failf(b, "downloading the result: HTTP %d %v", resp.StatusCode, err)
		return nil, nil
	}
	resp.Body = io.NopCloser(bytes.NewReader(b))
	return resp, b
}

// answerOf is a call's answer again, for reading it a second way.
func answerOf(c *call) *http.Response {
	return &http.Response{StatusCode: c.status, Header: c.header, Body: io.NopCloser(bytes.NewReader(c.body)),
		ContentLength: int64(len(c.body))}
}

func describeFormat(f neutral.AudioFormat) string {
	var parts []string
	for _, x := range []string{f.Container, f.Codec} {
		if x != "" {
			parts = append(parts, x)
		}
	}
	if f.SampleRate != nil {
		parts = append(parts, fmt.Sprintf("%d Hz", *f.SampleRate))
	}
	if len(parts) == 0 {
		return "format unstated"
	}
	return strings.Join(parts, " ")
}

// bill checks the usage of a probe's calls and prices it through package pricing (BillCalls), failing
// where a decoder leaves a count unmarked, the catalog prices a meter it states no way to count, or a
// quantity the calls used is unpriced; it returns what it saw, for the note.
func (r *runner) bill(p *probe, calls []Call) string {
	p.Helper()
	var usage []string
	for i, c := range calls {
		for _, g := range UsageGaps(c.Usage) {
			p.failf(p.body, "usage of call %d: %s", i+1, g)
		}
		usage = append(usage, DescribeUsage(c.Usage))
		if c.Usage != nil && c.Usage.Cost != nil {
			usage[i] += " reported=" + c.Usage.Cost.Currency + " " + c.Usage.Cost.Amount
		}
	}
	seen := "usage " + strings.Join(usage, " | ")
	a := r.attrs()
	b, err := BillCalls(r.c.Model, r.tg.Kind, a, r.c.Cost.Currency, calls)
	if err != nil {
		p.failf(nil, "pricing the usage: %v", err)
		return seen
	}
	meters := strings.Join(MetersOf(r.tg.Kind), ", ")
	switch {
	case b.Plans != nil:
		return seen + ", cost plan " + strings.Join(b.Plans, "|")
	case len(b.Unmeasured) > 0:
		return fmt.Sprintf("%s: the answer measures none of %s, which the catalog prices", seen, strings.Join(b.Unmeasured, ", "))
	case b.Assessment == nil:
		p.gapf("the catalog prices none of %s for %s at %s", meters, r.c.Model.ID, describe(a))
		return seen
	}
	for _, m := range b.Uncounted {
		p.gapf("the catalog prices %s for %s but states no way to count it (%s %s)", m.Meter, r.c.Model.ID, m.Reason, m.Component)
	}
	as := b.Assessment
	for _, m := range as.Missing {
		q := "?"
		if m.Quantity != nil {
			q = trimRat(m.Quantity)
		}
		switch m.Reason {
		case pricing.ReasonPlanBilled:
			continue
		case pricing.ReasonUnknownMeter:
			// a usage read into a meter the registry does not define: the reading is wrong, not the catalog
			p.failf(nil, "the usage names meter %s (%s used), which the registry does not define", m.Meter, q)
			continue
		}
		p.gapf("the catalog prices no %s (%s used) for %s at %s: %s", m.Meter, q, r.c.Model.ID, describe(a), m.Reason)
	}
	var qs []string
	for _, q := range b.Quantities {
		qs = append(qs, fmt.Sprintf("%s=%s (%s)", q.Meter, trimRat(q.Quantity), q.From))
	}
	cost := "unpriced"
	if as.Total != nil && as.Currency != "" {
		cost = as.Currency + " " + trimRat(as.Total)
	}
	return fmt.Sprintf("%s, billed %s, cost %s", seen, strings.Join(qs, " "), cost)
}

func (r *runner) speech(t *testing.T) {
	p := r.probe(t, "speech")
	codec, err := dialect.Lookup[*dialect.Speech](r.tg.Dialect)
	if err != nil {
		p.failf(nil, "%v", err)
		return
	}
	plan := PlanSpeech(r.c.Model)
	ctx, cancel := context.WithTimeout(context.Background(), audioTimeout)
	defer cancel()
	fixed, issues, err := fix(r, codec, SpeechRequest(r.c.ID, plan, neutral.FramingNone))
	r.logIssues(p, issues)
	if err != nil {
		p.failErr("speech request", nil, err)
		return
	}
	resp, c, err := sendFixed(ctx, r, p, codec, fixed)
	r.save(p, "speech", c)
	if err != nil {
		if err != errSent {
			p.failErr("speech request", c, err)
		}
		return
	}
	job := resp.Job != nil
	resp, body, ok := awaitJob(ctx, r, p, codec, resp, c.body, "speech", func(x *neutral.SpeechResponse) *neutral.Job { return x.Job })
	if !ok {
		return
	}
	p.body = body
	audio := resp.Audio.Data
	switch {
	case len(audio) > 0:
		if !job {
			r.readAudio(p, codec, fixed, c, audio)
		}
	case resp.Audio.URL != "":
		if _, audio = r.download(ctx, p, resp.Audio.URL); audio == nil {
			return
		}
	default:
		p.failf(body, "no audio in the answer (neither bytes nor a URL)")
		return
	}
	if len(audio) == 0 {
		p.failf(body, "the answer's audio is empty")
		return
	}
	format := resp.Format.Fill(fixed.Output)
	addFixture(Fixture{From: r.tg.Name(), Model: r.c.ID, Format: format, Data: audio})
	note := r.bill(p, []Call{{Request: fixed, Response: resp, Usage: resp.Usage}})
	p.note = fmt.Sprintf("%d audio bytes, %s, voice %q; %s", len(audio), describeFormat(format), plan.Voice, note)
}

// readAudio reads a whole speech answer again as it arrives (ReadAudio), where the codec can, and checks
// it gives the audio ReadResponse gave.
func (r *runner) readAudio(p *probe, codec *dialect.Speech, req *neutral.SpeechRequest, c *call, audio []byte) {
	p.Helper()
	b, err := codec.ReadAudio(answerOf(c), dialect.ForRequest(req))
	if errors.Is(err, errors.ErrUnsupported) {
		return
	}
	if err != nil {
		p.failf(c.body, "reading the answer as it arrives: %v", err)
		return
	}
	defer b.Close()
	if _, err := b.Format(); err != nil {
		p.failf(c.body, "the format of the answer as it arrives: %v", err)
	}
	got, err := io.ReadAll(b)
	if err != nil {
		p.failf(c.body, "reading the audio as it arrives: %v", err)
		return
	}
	if !bytes.Equal(got, audio) {
		p.failf(c.body, "the audio read as it arrives is %d bytes, read whole %d", len(got), len(audio))
	}
	if _, err := b.Response(); err != nil {
		p.failf(c.body, "the rest of the answer read as it arrives: %v", err)
	}
}

func (r *runner) speechStream(t *testing.T) {
	p := r.probe(t, "speech_stream")
	codec, err := dialect.Lookup[*dialect.Speech](r.tg.Dialect)
	if err != nil {
		p.failf(nil, "%v", err)
		return
	}
	if !codec.Streams() {
		p.skipf("the codec has no stream")
	}
	if d := r.c.Model.Delivery; d != nil && d.Streaming != nil && !*d.Streaming {
		p.skipf("the catalog says the model does not stream")
	}
	plan := PlanSpeech(r.c.Model)
	ctx, cancel := context.WithTimeout(context.Background(), audioTimeout)
	defer cancel()
	fixed, issues, err := fix(r, codec, SpeechRequest(r.c.ID, plan, plan.Framing))
	r.logIssues(p, issues)
	if err != nil {
		p.failErr("stream request", nil, err)
		return
	}
	if fixed.Stream == neutral.FramingNone {
		p.skipf("the check leaves no stream the dialect writes (asked %s)", plan.Framing)
	}
	hr, _, err := codec.NewRequest(ctx, fixed, r.opts...)
	if err != nil {
		p.failErr("stream request", nil, err)
		return
	}
	resp, c, ok := r.exchange(p, hr)
	if !ok {
		return
	}
	if resp.StatusCode/100 != 2 {
		whole(resp, c)
	}
	ev := codec.ReadStream(resp, dialect.ForRequest(fixed))
	defer ev.Close()
	var acc neutral.SpeechAccumulator
	var log rawLog
	n, audio, ended, first := 0, 0, false, true
	for ev.Next() {
		e := ev.Event()
		log.add(ev.Raw())
		n++
		if e.Type == neutral.SpeechHeartbeat {
			continue
		}
		if first && e.Type != neutral.SpeechStart {
			p.failf(log.tail(), "the stream's first event is %q, not start", e.Type)
		}
		first = false
		switch e.Type {
		case neutral.SpeechAudio:
			audio += len(e.Audio)
		case neutral.SpeechError:
			p.failf(log.tail(), "error event: %v", e.Error)
		case neutral.SpeechEnd:
			ended = true
		}
		if err := acc.Add(e); err != nil {
			p.failf(log.tail(), "event %d does not accumulate: %v", n, err)
		}
	}
	c.events = log.events
	if err := ev.Err(); err != nil && streamFailed(p, c, err, n, log.tail()) {
		r.save(p, "speech_stream", c)
		return
	}
	r.save(p, "speech_stream", c)
	if !ended {
		p.failf(log.tail(), "the stream ended without an end event (%d events)", n)
	}
	if audio == 0 {
		p.failf(log.tail(), "no audio in %d events", n)
	}
	out, serr := acc.Response()
	if serr != nil {
		p.failf(log.tail(), "stream error: %v", serr)
		return
	}
	p.body = log.tail()
	note := r.bill(p, []Call{{Request: fixed, Response: out, Usage: out.Usage}})
	p.note = fmt.Sprintf("%s, %d events, %d audio bytes, %s; %s", fixed.Stream, n, audio, describeFormat(out.Format), note)
}

// capture sends a speech target's request with the capture's member added and writes the answer, as it
// came, under EnvCapture: the request (method, path, body), the status and headers, and the body's bytes,
// every credential replaced by REDACTED. Nothing is decoded.
func (r *runner) capture(t *testing.T, cp Capture) {
	p := r.probe(t, "capture")
	dir, err := CaptureDir(os.Getenv, repoRoot())
	if err != nil {
		p.failf(nil, "%v", err)
		return
	}
	if dir == "" {
		p.skipf("set %s to capture the answer to %s %s=%s, which the codec does not read", EnvCapture, r.tg.Dialect, cp.Member, cp.Value)
	}
	codec, err := dialect.Lookup[*dialect.Speech](r.tg.Dialect)
	if err != nil {
		p.failf(nil, "%v", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), audioTimeout)
	defer cancel()
	fixed, issues, err := fix(r, codec, SpeechRequest(r.c.ID, PlanSpeech(r.c.Model), neutral.FramingNone))
	r.logIssues(p, issues)
	if err != nil {
		p.failErr("capture request", nil, err)
		return
	}
	hr, _, err := codec.NewRequest(ctx, fixed, r.opts...)
	if err != nil {
		p.failErr("capture request", nil, err)
		return
	}
	if hr.GetBody == nil {
		p.failf(nil, "the request has no body to set %s in", cp.Member)
		return
	}
	rc, err := hr.GetBody()
	if err != nil {
		p.failf(nil, "the request body: %v", err)
		return
	}
	b, _ := io.ReadAll(rc)
	nb, err := WithMember(b, cp.Member, cp.Value)
	if err != nil {
		p.failf(nil, "%v", err)
		return
	}
	hr.Body, hr.ContentLength = io.NopCloser(bytes.NewReader(nb)), int64(len(nb))
	hr.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(nb)), nil }
	resp, c, ok := r.exchange(p, hr)
	if !ok {
		return
	}
	whole(resp, c)
	out := filepath.Join(dir, r.tg.Provider.Key, r.tg.Site.Key, r.tg.Endpoint.Key, r.tg.Dialect)
	hs := map[string]string{}
	for k, v := range c.header {
		if !strings.EqualFold(k, "set-cookie") {
			hs[k] = strings.Join(v, ", ")
		}
	}
	reqDoc, _ := json.MarshalIndent(map[string]any{"target": r.tg.Name(), "model": r.c.ID, "method": c.method, "path": c.path,
		"body": jsonOrString(c.reqBody)}, "", "  ")
	respDoc, _ := json.MarshalIndent(map[string]any{"status": c.status, "headers": hs}, "", "  ")
	files := []struct {
		name string
		data []byte
	}{{cp.Name + ".request.json", append(reqDoc, '\n')}, {cp.Name + ".response.json", append(respDoc, '\n')}, {cp.Name + ".body", c.body}}
	if err := os.MkdirAll(out, 0o755); err != nil {
		p.failf(nil, "capture: %v", err)
		return
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(out, f.name), r.redact(f.data), 0o644); err != nil {
			p.failf(nil, "capture: %v", err)
			return
		}
	}
	if c.status/100 != 2 {
		p.failf(c.body, "capture: HTTP %d", c.status)
		return
	}
	p.note = fmt.Sprintf("%d bytes (%s) captured as %s.body", len(c.body), c.header.Get("Content-Type"), cp.Name)
}

// redact replaces every credential and account value in b by REDACTED.
func (r *runner) redact(b []byte) []byte {
	for _, s := range r.acc.Secrets {
		if len(s) >= 4 {
			b = bytes.ReplaceAll(b, []byte(s), []byte("REDACTED"))
		}
	}
	return b
}

// repoRoot is the module's root directory (where go.mod is, above the test's directory), "" if none.
func repoRoot() string {
	d, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d
		}
		up := filepath.Dir(d)
		if up == d {
			return ""
		}
		d = up
	}
}

func (r *runner) transcription(t *testing.T) {
	p := r.probe(t, "transcription")
	codec, err := dialect.Lookup[*dialect.Transcriptions](r.tg.Dialect)
	if err != nil {
		p.failf(nil, "%v", err)
		return
	}
	f, why, ok := PickFixture(r.c.Model, fixtureList())
	if !ok {
		p.skipf("%s", why)
	}
	ctx, cancel := context.WithTimeout(context.Background(), audioTimeout)
	defer cancel()
	fixed, issues, err := fix(r, codec, TranscriptionRequest(r.c.ID, f, neutral.FramingNone))
	r.logIssues(p, issues)
	if err != nil {
		p.failErr("transcription request", nil, err)
		return
	}
	resp, c, err := sendFixed(ctx, r, p, codec, fixed)
	r.save(p, "transcription", c)
	if err != nil {
		if err != errSent {
			p.failErr("transcription request", c, err)
		}
		return
	}
	resp, body, ok := awaitJob(ctx, r, p, codec, resp, c.body, "transcription", func(x *neutral.TranscriptionResponse) *neutral.Job { return x.Job })
	if !ok {
		return
	}
	p.body = body
	if strings.TrimSpace(resp.Text) == "" && resp.Result != nil && resp.Result.URL != "" {
		file, b := r.download(ctx, p, resp.Result.URL)
		if file == nil {
			return
		}
		x, err := codec.ReadResultFile(file)
		if err != nil {
			p.failf(b, "reading the result file: %v", err)
			return
		}
		if x.Usage == nil {
			x.Usage = resp.Usage
		}
		resp, p.body = x, b
	}
	text := strings.TrimSpace(resp.Text)
	if text == "" {
		p.failf(p.body, "no text in the transcript (%d segments)", len(resp.Segments))
	}
	heard, of := Heard(text)
	note := r.bill(p, []Call{{Request: fixed, Response: resp, Usage: resp.Usage}})
	p.note = fmt.Sprintf("%q (%d of %d words) from %s of %s; %s", text, heard, of, describeFormat(f.Format), f.From, note)
}

func (r *runner) transcriptionStream(t *testing.T) {
	p := r.probe(t, "transcription_stream")
	codec, err := dialect.Lookup[*dialect.Transcriptions](r.tg.Dialect)
	if err != nil {
		p.failf(nil, "%v", err)
		return
	}
	if !codec.Streams() {
		p.skipf("the codec has no stream")
	}
	if d := r.c.Model.Delivery; d != nil && d.Streaming != nil && !*d.Streaming {
		p.skipf("the catalog says the model does not stream")
	}
	f, why, ok := PickFixture(r.c.Model, fixtureList())
	if !ok {
		p.skipf("%s", why)
	}
	ctx, cancel := context.WithTimeout(context.Background(), audioTimeout)
	defer cancel()
	fixed, issues, err := fix(r, codec, TranscriptionRequest(r.c.ID, f, neutral.FramingEvents))
	r.logIssues(p, issues)
	if err != nil {
		p.failErr("stream request", nil, err)
		return
	}
	if fixed.Stream == neutral.FramingNone {
		p.skipf("the check leaves no stream the dialect writes")
	}
	hr, _, err := codec.NewRequest(ctx, fixed, r.opts...)
	if err != nil {
		p.failErr("stream request", nil, err)
		return
	}
	resp, c, ok := r.exchange(p, hr)
	if !ok {
		return
	}
	if resp.StatusCode/100 != 2 {
		whole(resp, c)
	}
	ev := codec.ReadStream(resp, dialect.ForRequest(fixed))
	defer ev.Close()
	var acc neutral.TranscriptionAccumulator
	var log rawLog
	n, first := 0, true
	for ev.Next() {
		e := ev.Event()
		log.add(ev.Raw())
		n++
		if e.Type == neutral.TranscriptHeartbeat {
			continue
		}
		if first && (e.Type != neutral.TranscriptStart || e.TextSource == "") {
			p.failf(log.tail(), "the stream's first event is %q (text source %q), not a start naming its text source", e.Type, e.TextSource)
		}
		first = false
		if e.Type == neutral.TranscriptError {
			p.failf(log.tail(), "error event: %v", e.Error)
		}
		if err := acc.Add(e); err != nil {
			p.failf(log.tail(), "event %d does not accumulate: %v", n, err)
		}
	}
	c.events = log.events
	if err := ev.Err(); err != nil && streamFailed(p, c, err, n, log.tail()) {
		r.save(p, "transcription_stream", c)
		return
	}
	r.save(p, "transcription_stream", c)
	if !acc.Ended() {
		p.failf(log.tail(), "the stream ended without an end event (%d events)", n)
	}
	out, serr := acc.Response()
	if serr != nil {
		p.failf(log.tail(), "stream error: %v", serr)
		return
	}
	p.body = log.tail()
	text := strings.TrimSpace(out.Text)
	if text == "" {
		p.failf(p.body, "no text in the streamed transcript (%d events)", n)
	}
	heard, of := Heard(text)
	note := r.bill(p, []Call{{Request: fixed, Response: out, Usage: out.Usage}})
	p.note = fmt.Sprintf("%s, %d events, %q (%d of %d words); %s", fixed.Stream, n, text, heard, of, note)
}

func (r *runner) embedding(t *testing.T) {
	p := r.probe(t, "embedding")
	codec, err := dialect.Lookup[*dialect.Embeddings](r.tg.Dialect)
	if err != nil {
		p.failf(nil, "%v", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), audioTimeout)
	defer cancel()
	fixed, issues, err := fix(r, codec, EmbeddingRequest(r.c.ID))
	r.logIssues(p, issues)
	if err != nil {
		p.failErr("embedding request", nil, err)
		return
	}
	reqs := []*neutral.EmbeddingRequest{fixed}
	var plan *neutral.EmbeddingPlan
	if n := EmbeddingSplit(r.c.Model, issues); n > 0 && n < len(fixed.Inputs) {
		if plan, err = neutral.SplitEmbeddings(fixed, n); err != nil {
			p.failf(nil, "splitting the inputs: %v", err)
			return
		}
		reqs = plan.Requests
	}
	resps := make([]*neutral.EmbeddingResponse, len(reqs))
	calls := make([]Call, len(reqs))
	for k, q := range reqs {
		sample := "embedding"
		if len(reqs) > 1 {
			sample = fmt.Sprintf("embedding_%d", k+1)
		}
		resp, c, err := sendFixed(ctx, r, p, codec, q)
		r.save(p, sample, c)
		if err != nil {
			if err != errSent {
				p.failErr(sample+" request", c, err)
			}
			return
		}
		job := resp.Job != nil
		resp, body, ok := awaitJob(ctx, r, p, codec, resp, c.body, sample, func(x *neutral.EmbeddingResponse) *neutral.Job { return x.Job })
		if !ok {
			return
		}
		p.body = body
		if len(resp.Vectors) == 0 && resp.Result != nil && resp.Result.URL != "" {
			file, b := r.download(ctx, p, resp.Result.URL)
			if file == nil {
				return
			}
			x, err := codec.ReadResultFile(file)
			if err != nil {
				p.failf(b, "reading the result file: %v", err)
				return
			}
			if x.Usage == nil {
				x.Usage = resp.Usage
			}
			resp, p.body = x, b
		} else if !job {
			r.readVectors(p, codec, c, resp)
		}
		resps[k], calls[k] = resp, Call{Request: q, Usage: resp.Usage}
	}
	merged := resps[0]
	if plan != nil {
		if merged, err = plan.Merge(resps, make([]error, len(resps))); err != nil {
			p.failf(nil, "merging the answers: %v", err)
			return
		}
	}
	seen := map[int]bool{}
	dims := map[int]bool{}
	for i, v := range merged.Vectors {
		seen[v.Input] = true
		dims[v.Dimensions] = true
		if n, ok := vectorLen(&v); ok && (v.Dimensions <= 0 || n != v.Dimensions) {
			p.failf(p.body, "vector %d (%s) has %d values for %d dimensions", i, v.Type, n, v.Dimensions)
		}
	}
	for i := range EmbeddingTexts {
		if !seen[i] {
			p.failf(p.body, "no vector for input %d (%d records)", i, len(merged.Vectors))
		}
	}
	for _, f := range merged.Failures {
		p.failf(p.body, "input %d failed: %v", f.Input, f.Error)
	}
	var ds []string
	for d := range dims {
		ds = append(ds, fmt.Sprint(d))
	}
	sort.Strings(ds)
	note := r.bill(p, calls)
	p.note = fmt.Sprintf("%d vector(s) of %s dimensions in %d request(s); %s", len(merged.Vectors), strings.Join(ds, "/"), len(reqs), note)
}

// readVectors reads an embedding answer again record by record (ReadEmbeddings), where the codec can,
// and checks it gives the records ReadResponse gave.
func (r *runner) readVectors(p *probe, codec *dialect.Embeddings, c *call, resp *neutral.EmbeddingResponse) {
	p.Helper()
	b, err := codec.ReadEmbeddings(answerOf(c))
	if errors.Is(err, errors.ErrUnsupported) {
		return
	}
	if err != nil {
		p.failf(c.body, "reading the embeddings record by record: %v", err)
		return
	}
	defer b.Close()
	n := 0
	for b.Next() {
		v := b.Vector()
		if n < len(resp.Vectors) && (v.Input != resp.Vectors[n].Input || v.Dimensions != resp.Vectors[n].Dimensions) {
			p.failf(c.body, "record %d read as it arrives embeds input %d in %d dimensions; read whole, input %d in %d",
				n, v.Input, v.Dimensions, resp.Vectors[n].Input, resp.Vectors[n].Dimensions)
		}
		n++
	}
	if err := b.Err(); err != nil {
		p.failf(c.body, "reading the embeddings record by record: %v", err)
		return
	}
	if n != len(resp.Vectors) {
		p.failf(c.body, "%d records read as they arrive, %d read whole", n, len(resp.Vectors))
	}
	if _, err := b.Response(); err != nil {
		p.failf(c.body, "the rest of the embedding answer: %v", err)
	}
}

// vectorLen is the number of values a record carries, for its type; false for sparse records.
func vectorLen(v *neutral.Vector) (int, bool) {
	switch v.Type {
	case neutral.VectorFloat:
		return len(v.Float), true
	case neutral.VectorInt8:
		return len(v.Int8), true
	case neutral.VectorUint8:
		return len(v.Uint8), true
	case neutral.VectorBinary, neutral.VectorUbinary:
		return len(v.Bits) * 8, true
	}
	return 0, false
}
