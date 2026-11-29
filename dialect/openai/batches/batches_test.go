package batches

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// Test data, checked 2026-11-18: create_request.json, created.json, retrieved.json, list.json,
// cancelling.json and reference.json (the reference's full schema example) are the examples of
// https://developers.openai.com/api/reference/resources/batches/methods/create, retrieve, list and cancel;
// moonshot_input.jsonl and moonshot_output.jsonl are the lines of https://platform.kimi.ai/docs/guide/use-batch-api.
// Moonshot documents no batch object example: moonshot_batch.json and moonshot_create_request.json follow
// the BatchObject and BatchCreateRequest schemas of its OpenAPI document (assembled).

func roundTrip(t *testing.T, file string) *neutral.BatchResponse {
	t.Helper()
	body := dialecttest.Read(t, "testdata/"+file)
	r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	out, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, file, body, out.Body)
	return r
}

func TestResponses(t *testing.T) {
	r := roundTrip(t, "created.json")
	if b := r.Batches[0]; b.ID != "batch_abc123" || b.Status != neutral.JobPending || b.Detail != "validating" || b.Input.FileID != "file-abc123" || b.Output != nil {
		t.Errorf("%+v", b)
	}
	r = roundTrip(t, "retrieved.json")
	if b := r.Batches[0]; b.Status != neutral.JobCompleted || b.Output.FileID != "file-cvaTdG" || b.Counts.Failed != 5 || b.CompletedAt != 1711493163 ||
		b.ExpiresAt != 1711557933 || b.Metadata["customer_id"] != "user_123456789" {
		t.Errorf("%+v", b)
	}
	r = roundTrip(t, "cancelling.json")
	if b := r.Batches[0]; b.Status != neutral.JobRunning || b.Detail != "cancelling" {
		t.Errorf("%+v", b)
	}
	r = roundTrip(t, "list.json")
	if len(r.Batches) != 1 || r.HasMore {
		t.Errorf("%+v", r)
	}
	r = roundTrip(t, "reference.json")
	if b := r.Batches[0]; b.Usage == nil || b.Usage.InputTokens != 0 || b.Error == nil || b.Error.Code != "code" || b.Model != "model" {
		t.Errorf("%+v", b)
	}
	r = roundTrip(t, "moonshot_batch.json")
	if b := r.Batches[0]; b.Window != "3d" || b.Status != neutral.JobRunning {
		t.Errorf("%+v", b)
	}
	// changed usage is written from the neutral counts
	b := r.Batches[0]
	b.Usage = &neutral.Usage{InputTokens: 100, CacheReadTokens: 20, OutputTokens: 30, ReasoningTokens: 10,
		Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageCacheReadTokens | neutral.UsageReasoningTokens}
	out, _ := codec{}.EncodeResponse(&neutral.BatchResponse{Batches: []neutral.Batch{b}}, wire.ResponseOptions{})
	if !bytes.Contains(out.Body, []byte(`"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":20},"output_tokens":30,"output_tokens_details":{"reasoning_tokens":10},"total_tokens":130}`)) {
		t.Errorf("%s", out.Body)
	}
}

func TestRequests(t *testing.T) {
	for _, f := range []string{"create_request.json", "moonshot_create_request.json"} {
		body := dialecttest.Read(t, "testdata/"+f)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
		if err != nil || r.Operation != neutral.OpCreate || r.Input.FileID == "" {
			t.Fatalf("%+v %v", r, err)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(err, d.Issues)
		}
		jsontest.Same(t, f, body, w.Body.Flat())
	}
	limit := 20
	for _, tc := range []struct {
		r            neutral.BatchRequest
		method, path string
	}{
		{neutral.BatchRequest{Operation: neutral.OpList, Page: &neutral.Page{Limit: &limit, After: "batch_abc123"}}, "GET", "batches?after=batch_abc123&limit=20"},
		{neutral.BatchRequest{Operation: neutral.OpGet, ID: "batch_abc123"}, "GET", "batches/batch_abc123"},
		{neutral.BatchRequest{Operation: neutral.OpCancel, ID: "batch_abc123"}, "POST", "batches/batch_abc123/cancel"},
	} {
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(&tc.r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(&tc.r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 || w.Method != tc.method || w.Path != tc.path {
			t.Errorf("%s: %+v %v", tc.r.Operation, w, err)
			continue
		}
		back, err := codec{}.DecodeRequest(w.Inbound())
		if err != nil || back.Operation != tc.r.Operation || back.ID != tc.r.ID {
			t.Errorf("%s: %+v %v", tc.r.Operation, back, err)
		}
	}
	if id, ok := (codec{}).DecodePoll(codec{}.EncodePoll("batch_abc123").Inbound()); !ok || id != "batch_abc123" {
		t.Errorf("%s %v", id, ok)
	}
	noInput := &neutral.BatchRequest{Operation: neutral.OpCreate, Endpoint: "/v1/chat/completions", Window: "24h"}
	if _, err := (codec{}).EncodeRequest(noInput, wire.EncodeOptions{}); err == nil {
		t.Error("a batch without an input file encoded")
	}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(noInput, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || !dialecttest.Has(d, "input", "input_file_required") || d.Issues[0].Kind != wire.Required {
		t.Errorf("no input: %v", d.Issues)
	}
	del := &neutral.BatchRequest{Operation: neutral.OpDelete, ID: "x"}
	if _, err := (codec{}).EncodeRequest(del, wire.EncodeOptions{}); err == nil {
		t.Error("delete encoded")
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(del, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "operation", "operation_unrepresentable") || d.Issues[0].Kind != wire.Invalid {
		t.Errorf("delete: %v", d.Issues)
	}
	// what the API has no place for is removed by the first actions: before and order together
	w, d := dialecttest.Encode(t, codec{}, &neutral.BatchRequest{Operation: neutral.OpList, Page: &neutral.Page{Limit: &limit, Before: "b", Order: "asc"}}, wire.EncodeOptions{})
	if w.Path != "batches?limit=20" || len(d.Issues) != 1 || !dialecttest.Has(d, "page", "field_unrepresentable") || len(d.Issues[0].Actions[0].Edits) != 2 {
		t.Errorf("list: %s %v", w.Path, d.Issues)
	}
	w, d = dialecttest.Encode(t, codec{}, &neutral.BatchRequest{Operation: neutral.OpCreate, Input: &neutral.Media{FileID: "file-1"}, Endpoint: "/v1/chat/completions",
		Window: "24h", Model: "m", Name: "n"}, wire.EncodeOptions{})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "model", "field_unrepresentable") || !dialecttest.Has(d, "name", "field_unrepresentable") ||
		string(w.Body.Flat()) != `{"input_file_id":"file-1","endpoint":"/v1/chat/completions","completion_window":"24h"}` {
		t.Errorf("create: %s %v", w.Body.Flat(), d.Issues)
	}
}

func TestLines(t *testing.T) {
	in := dialecttest.Read(t, "testdata/moonshot_input.jsonl")
	lines, err := DecodeInput(bytes.NewReader(in))
	if err != nil || len(lines) != 1 || lines[0].URL != "/v1/chat/completions" {
		t.Fatalf("%+v %v", lines, err)
	}
	// the body is the chat codec's
	cc, _ := wire.CodecOf[wire.Codec](chat.Name)
	req, err := cc.DecodeRequest(&wire.Inbound{Method: "POST", Path: chat.Path, Body: lines[0].Body})
	if err != nil || req.Model != "kimi-k3.1-pro" {
		t.Fatalf("%+v %v", req, err)
	}
	hr, _, err := chat.Completions.NewRequest(context.Background(), req, dialect.WithBaseURL("https://api.moonshot.ai/v1"))
	if err != nil {
		t.Fatal(err)
	}
	line, err := InputLine("request-1", hr)
	if err != nil {
		t.Fatal(err)
	}
	out, err := EncodeInput([]Line{line})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "input line", bytes.TrimSpace(in), bytes.TrimSpace(out))

	results, err := DecodeOutput(bytes.NewReader(dialecttest.Read(t, "testdata/moonshot_output.jsonl")))
	if err != nil || len(results) != 1 || results[0].Err() != nil {
		t.Fatalf("%+v %v", results, err)
	}
	resp, err := chat.Completions.ReadResponse(results[0].HTTPResponse())
	if err != nil || resp.Parts[0].Text != "This text belongs to the Technology category." || resp.Usage.InputTokens != 30 {
		t.Errorf("%+v %v", resp, err)
	}
	failed, _ := DecodeOutput(bytes.NewReader([]byte(`{"id":"r2","custom_id":"request-2","response":null,"error":{"code":"invalid_request","message":"bad body"}}` + "\n")))
	if e := failed[0].Err(); e == nil || e.Message != "bad body" || failed[0].HTTPResponse() != nil {
		t.Errorf("%+v", failed[0])
	}
}

// A batch is polled with NewPoll and ReadResponse until it ends.
func TestPoll(t *testing.T) {
	states := [][]byte{dialecttest.Read(t, "testdata/created.json"), dialecttest.Read(t, "testdata/retrieved.json")}
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/batches/batch_abc123" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(states[min(n, len(states)-1)])
		n++
	}))
	defer srv.Close()
	for {
		req, err := Batches.NewPoll(context.Background(), "batch_abc123", dialect.WithBaseURL(srv.URL+"/v1"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r, err := Batches.ReadResponse(resp)
		if err != nil {
			t.Fatal(err)
		}
		if r.Batches[0].Status == neutral.JobCompleted {
			break
		}
		if n > 5 {
			t.Fatal("the batch never ended")
		}
	}
	if n != 2 {
		t.Fatalf("%d polls", n)
	}
}
