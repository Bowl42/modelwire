package crosstest

import (
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/neutral"
)

// The doc samples leave many neutral fields unset; the fixtures set every one of them (a test checks
// that, so a field added to the neutral types must be added here), as a caller would write them, with the
// data only one dialect takes marked with the dialect it came from.

func ptr[T any](v T) *T { return &v }

func raw(s string) json.RawMessage { return json.RawMessage(s) }

func richRequest() *neutral.Request {
	text := func(s string) neutral.Part { return neutral.Part{Type: neutral.PartText, Text: s} }
	return &neutral.Request{
		Model:  "m",
		System: []neutral.Part{{Type: neutral.PartText, Text: "Be careful.", Cache: &neutral.Cache{TTL: "5m"}}},
		Messages: []neutral.Message{
			{Role: neutral.RoleUser, Extra: neutral.Extra{"openai.chat_completions": {"name": raw(`"ada"`)}}, Parts: []neutral.Part{
				{Type: neutral.PartText, Text: "Look at these.", Extra: neutral.Extra{"openai.chat_completions": {"x_tag": raw(`"t"`)}}},
				{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: []byte("\x89PNG\r\n\x1a\n"), Filename: "a.png", Detail: "high"}},
				{Type: neutral.PartDocument, Media: &neutral.Media{MIMEType: "application/pdf", URL: "https://example.com/r.pdf",
					Title: "Report", Context: "Q3", Citations: true}},
				{Type: neutral.PartAudio, Media: &neutral.Media{MIMEType: "audio/wav", Data: []byte("RIFF")}},
				{Type: neutral.PartVideo, Media: &neutral.Media{MIMEType: "video/mp4", URL: "https://example.com/v.mp4"}},
				{Type: neutral.PartFile, Origin: "openai.responses", Media: &neutral.Media{FileID: "file-1"}},
			}},
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{
				{Type: neutral.PartReasoning, Origin: "anthropic.messages", ID: "rs_1", Group: "g1", Signature: "sig",
					Reasoning: &neutral.Reasoning{Text: "Thinking it over.", Summary: true, Encrypted: "enc"}},
				{Type: neutral.PartText, Text: "Here is the news.", Origin: "anthropic.messages", Citations: []neutral.Citation{{
					Type: "url", URL: "https://example.com/n", Title: "News", CitedText: "news",
					Raw: raw(`{"type":"web_search_result_location","url":"https://example.com/n","title":"News","cited_text":"news","encrypted_index":"x"}`)}}},
				{Type: neutral.PartText, Text: "The report agrees.", Citations: []neutral.Citation{{Type: "document", Title: "Report",
					CitedText: "agrees", Document: ptr(0), FileID: "file-2", Start: ptr(4), End: ptr(10)}}},
				{Type: neutral.PartServerToolCall, Origin: "anthropic.messages", ServerToolCall: &neutral.ServerToolCall{ID: "srv_1",
					Name: "web_search", Input: raw(`{"query":"news"}`)}},
				{Type: neutral.PartServerToolResult, Origin: "anthropic.messages", ServerToolResult: &neutral.ServerToolResult{
					CallID: "srv_1", Name: "web_search", Type: "web_search_tool_result", Content: raw(`[]`)}},
				{Type: neutral.PartOpaque, Origin: "anthropic.messages", Raw: raw(`{"type":"container_upload","file_id":"f"}`)},
				{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "call_1", Name: "get_weather", Arguments: raw(`{"city":"Paris"}`)}},
			}},
			{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, Cache: &neutral.Cache{},
				ToolResult: &neutral.ToolResult{CallID: "call_1", Name: "get_weather", IsError: true, Content: []neutral.Part{
					text("18C"), {Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: []byte("\x89PNG")}}}}}}},
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartRefusal, Text: "I can't."}}},
			{Role: neutral.RoleSystem, Parts: []neutral.Part{text("Be brief.")}},
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartToolCall,
				ToolCall: &neutral.ToolCall{ID: "call_2", Name: "run_sql", Input: "SELECT 1;", Freeform: true}}}},
			{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult,
				ToolResult: &neutral.ToolResult{CallID: "call_2", Name: "run_sql", Content: []neutral.Part{text("1 row")}}}}},
			{Role: neutral.RoleUser, Parts: []neutral.Part{text("Thanks.")}},
		},
		Tools: []neutral.Tool{
			{Name: "get_weather", Description: "Weather", Parameters: raw(`{"type":"object","properties":{"city":{"type":"string"}}}`),
				Strict: ptr(true), Cache: &neutral.Cache{TTL: "1h"}, Extra: neutral.Extra{"anthropic.messages": {"input_examples": raw(`[]`)}}},
			{Name: "run_sql", Description: "SQL", Freeform: true, Grammar: map[string]json.RawMessage{
				"openai.responses": raw(`{"type":"grammar","syntax":"lark","definition":"start: /.+/"}`)}},
			{Builtin: "web_search", Config: map[string]json.RawMessage{"anthropic.messages": raw(`{"max_uses":3}`)}},
			{Builtin: "shell", Client: true},
			{Raw: map[string]json.RawMessage{"openai.responses": raw(`{"type":"tool_of_a_later_release"}`)}},
		},
		ToolChoice:        &neutral.ToolChoice{Mode: neutral.ToolNamed, Name: "get_weather"},
		ParallelToolCalls: ptr(false),
		MaxOutputTokens:   ptr(1024),
		Temperature:       ptr(0.5),
		TopP:              ptr(0.9),
		TopK:              ptr(40),
		Stop:              []string{"END"},
		Seed:              ptr(int64(7)),
		Thinking: &neutral.Thinking{Mode: "enabled", Level: "high", Budget: ptr(2048), Display: "summarized", On: ptr(true),
			Shown: ptr(true), Retain: ptr(true), Split: ptr(true), Control: "anthropic_thinking", Origin: "anthropic.messages"},
		Output:           &neutral.OutputFormat{Type: "json_schema", Name: "answer", Schema: raw(`{"type":"object"}`), Strict: ptr(true)},
		OutputModalities: []string{"text", "audio"},
		Speech: &neutral.ChatSpeech{
			Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "voice_1", Custom: true, Provider: "google", Site: "gemini", Origin: "google.generate_content"},
				Extra: neutral.Extra{"google.interactions": {"language": raw(`"en-US"`)}}},
			Format: neutral.AudioFormat{Container: "none", Codec: "pcm", PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"},
				SampleRate: ptr(24000), Channels: ptr(1), Bitrate: ptr(384000)},
			Extra: neutral.Extra{"google.generate_content": {"languageCode": raw(`"en-US"`)}}},
		ServiceMode:        "priority",
		InferenceGeo:       "us",
		Features:           []string{"thinking.interleaved"},
		Stream:             true,
		User:               "u-1",
		Metadata:           map[string]string{"ticket": "T-1"},
		Store:              ptr(true),
		PreviousResponseID: "resp_0",
		Extra:              neutral.Extra{"openai.chat_completions": {"logprobs": raw(`true`)}},
	}
}

// voiceRequests ask for audio in the voices a request can choose besides a voice's id: a recording to
// imitate, and a mix (the fixtures set every field of a Voice, which takes one of them at a time).
func voiceRequests() []*neutral.Request {
	ask := func(v *neutral.Voice) *neutral.Request {
		return &neutral.Request{Model: "m", Messages: []neutral.Message{{Role: neutral.RoleUser,
			Parts: []neutral.Part{{Type: neutral.PartText, Text: "Say hello."}}}},
			OutputModalities: []string{"audio"}, Speech: &neutral.ChatSpeech{Voice: v, Format: neutral.AudioFormat{Container: "wav"}}}
	}
	return []*neutral.Request{
		ask(&neutral.Voice{Reference: &neutral.Media{MIMEType: "audio/wav", Data: []byte("RIFF")}, ReferenceText: "Hello."}),
		ask(&neutral.Voice{Mix: []neutral.VoiceWeight{{Voice: neutral.VoiceRef{ID: "alloy"}, Weight: 1}, {Voice: neutral.VoiceRef{ID: "ash"}, Weight: 2}}}),
	}
}

func richResponse() *neutral.Response {
	return &neutral.Response{
		ID:    "resp_1",
		Model: "m",
		Parts: []neutral.Part{
			{Type: neutral.PartReasoning, Origin: "anthropic.messages", Signature: "sig",
				Reasoning: &neutral.Reasoning{Text: "Considering.", Summary: true}},
			{Type: neutral.PartReasoning, Origin: "openai.responses", Reasoning: &neutral.Reasoning{Encrypted: "enc"}},
			{Type: neutral.PartText, Text: "Paris is sunny.", Citations: []neutral.Citation{{Type: "url", URL: "https://example.com/w",
				Title: "Weather", CitedText: "sunny", Start: ptr(0), End: ptr(5)}}},
			{Type: neutral.PartServerToolCall, Origin: "anthropic.messages", ServerToolCall: &neutral.ServerToolCall{ID: "srv_1",
				Name: "web_search", Input: raw(`{"query":"weather"}`)}},
			{Type: neutral.PartServerToolResult, Origin: "anthropic.messages", ServerToolResult: &neutral.ServerToolResult{
				CallID: "srv_1", Name: "web_search", Type: "web_search_tool_result", Content: raw(`[]`)}},
			{Type: neutral.PartServerToolResult, Origin: "google.interactions", ServerToolResult: &neutral.ServerToolResult{
				CallID: "gs_1", Name: "web_search", Type: "google_search_result", Content: raw(`[]`), IsError: true}},
			{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: []byte("\x89PNG")}},
			{Type: neutral.PartRefusal, Text: "Not that part."},
			{Type: neutral.PartAudio, ID: "audio_1", Origin: "openai.chat_completions", Media: &neutral.Media{MIMEType: "audio/wav", Data: []byte("RIFFWAVE")},
				Audio: &neutral.SpokenAudio{Format: neutral.AudioFormat{Container: "wav"}, Transcript: "It is sunny.", ExpiresAt: 1700000000,
					Words: []neutral.Word{{Text: "It", Start: 0.1, End: 0.2, SegmentID: "s0", Speaker: "A",
						Extra: neutral.Extra{"openai.chat_completions": {"logprob": raw(`-0.1`)}}}}}},
			{Type: neutral.PartOpaque, Origin: "openai.responses", Raw: raw(`{"type":"item_of_a_later_release","id":"x_1"}`)},
			{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "call_1", Name: "get_weather", Arguments: raw(`{"city":"Paris"}`)}},
			{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "call_2", Name: "run_sql", Input: "SELECT 1;", Freeform: true}},
		},
		StopReason:   neutral.StopToolCall,
		StopDetail:   "tool_use",
		StopSequence: "END",
		Usage: &neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageCacheReadTokens |
			neutral.UsageReasoningTokens | neutral.UsageToolInputTokens, InputSplit: true, Calls: 1, InputTokens: 1000, CacheReadTokens: 200, CacheWriteTokens: map[string]int{"5m": 100, "1h": 50, "": 10},
			OutputTokens: 300, ReasoningTokens: 120, InputByModality: map[string]int{"text": 900, "image": 100},
			CacheReadByModality: map[string]int{"text": 200}, ToolUses: map[string]int{"web_search": 1}, ToolInputTokens: 30,
			OutputByModality: map[string]int{"text": 300}, Units: map[string]neutral.Decimal{"images_out": "1"},
			Cost: &neutral.Cost{Amount: "0.0123", Currency: "USD"}, Unread: []neutral.UnreadCount{{Name: "x_units", Value: raw(`"1"`), Count: neutral.CountIn(neutral.UsageUnits, "videos_out")}},
			Extra: neutral.Extra{"anthropic.messages": {"inference_geo": raw(`"us"`)}},
			Raw:   raw(`{"input_tokens":790,"output_tokens":300}`)},
		ServiceMode: "priority",
		Job: &neutral.Job{ID: "job_1", Status: neutral.JobFailed, Detail: "FAILED", Progress: ptr(100), ExpiresAt: 1700000000,
			Error: &neutral.Error{Kind: neutral.ErrServer, Status: 500, Message: "failed", Type: "server_error", Code: "E1", Param: "x",
				Reason: neutral.ReasonInvalidMessages, Category: "c", Tool: "t", CallID: "call_1", RateLimitSource: neutral.RateLimitAccount, Relayed: true, RetryAfter: time.Second,
				Meta: neutral.Meta{RequestID: "req_1", RetryAfter: time.Second, Retryable: neutral.RetryCan,
					RateLimits: []neutral.RateLimit{{Name: "requests", Limit: 60, Remaining: 59, Reset: time.Second}}},
				Cause: io.ErrUnexpectedEOF, Raw: raw(`{"error":{"message":"fai`), RawTruncated: true,
				Origin: "zhipu.chat_async", Extra: neutral.Extra{"zhipu.chat_async": {"metadata": raw(`{"a":1}`)}}},
			Output: &neutral.Media{URL: "s3://bucket/out/"}},
		Origin: "anthropic.messages",
		Extra:  neutral.Extra{"anthropic.messages": {"container": raw(`{"id":"c"}`)}},
	}
}

// streamOf turns a response into the events a stream of it carries: each part opened, its content in
// two deltas where it streams (text, reasoning, tool call arguments, citations, signatures), then closed
// complete; usage before the end.
func streamOf(r *neutral.Response) []neutral.Event {
	// a whole answer turned into a stream knows its usage at its start: the start carries it (a dialect
	// whose stream states usage at the start writes it there)
	es := []neutral.Event{{Type: neutral.EventStart, Response: &neutral.Response{ID: r.ID, Model: r.Model, Origin: r.Origin,
		ServiceMode: r.ServiceMode, Usage: r.Usage}}}
	half := func(s string) (string, string) { return s[:len(s)/2], s[len(s)/2:] }
	for i, p := range r.Parts {
		start := p
		var deltas []neutral.Delta
		switch {
		case p.Type == neutral.PartText || p.Type == neutral.PartRefusal:
			start.Text, start.Citations = "", nil
			a, b := half(p.Text)
			deltas = append(deltas, neutral.Delta{Text: a}, neutral.Delta{Text: b})
			for _, c := range p.Citations {
				c := c
				deltas = append(deltas, neutral.Delta{Citation: &c})
			}
		case p.Type == neutral.PartReasoning && p.Reasoning.Text != "":
			start.Reasoning, start.Signature = &neutral.Reasoning{Summary: p.Reasoning.Summary}, ""
			a, b := half(p.Reasoning.Text)
			deltas = append(deltas, neutral.Delta{Text: a}, neutral.Delta{Text: b})
			if p.Signature != "" {
				deltas = append(deltas, neutral.Delta{Signature: p.Signature})
			}
		case p.Type == neutral.PartAudio:
			m, a := *p.Media, *p.Audio
			start.Media, start.Audio = &neutral.Media{MIMEType: m.MIMEType}, &neutral.SpokenAudio{Format: a.Format, Words: a.Words, ExpiresAt: a.ExpiresAt}
			x, y := m.Data[:len(m.Data)/2], m.Data[len(m.Data)/2:]
			t1, t2 := half(a.Transcript)
			deltas = append(deltas, neutral.Delta{Media: &neutral.Media{Data: x}, Text: t1}, neutral.Delta{Media: &neutral.Media{Data: y}, Text: t2})
		case p.Type == neutral.PartToolCall:
			c := *p.ToolCall
			body := string(c.Arguments)
			if c.Freeform {
				body = c.Input
			}
			c.Arguments, c.Input = nil, ""
			start.ToolCall = &c
			a, b := half(body)
			deltas = append(deltas, neutral.Delta{Text: a}, neutral.Delta{Text: b})
		}
		es = append(es, neutral.Event{Type: neutral.EventPartStart, Index: i, Part: &start})
		for j := range deltas {
			es = append(es, neutral.Event{Type: neutral.EventDelta, Index: i, Delta: &deltas[j]})
		}
		complete := p
		es = append(es, neutral.Event{Type: neutral.EventPartEnd, Index: i, Part: &complete})
	}
	es = append(es, neutral.Event{Type: neutral.EventUsage, Usage: r.Usage})
	es = append(es, neutral.Event{Type: neutral.EventEnd, Response: &neutral.Response{StopReason: r.StopReason, StopDetail: r.StopDetail,
		StopSequence: r.StopSequence, Usage: r.Usage, ServiceMode: r.ServiceMode, Extra: r.Extra}})
	return es
}

// setFields lists the fields set anywhere in v, as Type.field.
func setFields(v reflect.Value, out map[string]bool) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			setFields(v.Elem(), out)
		}
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			if !t.Field(i).IsExported() {
				continue
			}
			if t.Field(i).Anonymous {
				setFields(v.Field(i), out)
				continue
			}
			if !v.Field(i).IsZero() {
				out[t.Name()+"."+t.Field(i).Name] = true
			}
			setFields(v.Field(i), out)
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			setFields(v.Index(i), out)
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			setFields(v.MapIndex(k), out)
		}
	}
}

// allFields lists the fields of a type and the neutral struct types it holds, as Type.field.
func allFields(t reflect.Type, out map[string]bool) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || !strings.HasSuffix(t.PkgPath(), "/neutral") {
		return
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		if f.Anonymous {
			allFields(f.Type, out)
			continue
		}
		key := t.Name() + "." + f.Name
		if out[key] {
			continue
		}
		out[key] = true
		allFields(f.Type, out)
	}
}

// Every field of the neutral request and response types is set in the fixtures, and the fixture's stream
// makes the fixture response (but its job, which streams do not carry).
func TestFixturesSetEveryField(t *testing.T) {
	want, got := map[string]bool{}, map[string]bool{}
	// a usage whose scalar counts could not be read (the rich response states every scalar count): one
	// written as none, one stated twice and unconfirmed; its input left out (a dialect's mark)
	partial := &neutral.Usage{OutputTokens: 5, Reported: neutral.UsageOutputTokens,
		Marks: neutral.UsageMarks{Of: "openai.chat_completions", Bits: 1},
		Unread: []neutral.UnreadCount{{Name: "x_count", Value: raw(`"7"`), Count: neutral.CountOf(neutral.UsageInputTokens)},
			{Name: "y_count", Value: raw(`4`), Count: neutral.CountOf(neutral.UsageCacheReadTokens), Unconfirmed: "z_count"}}}
	// namespace tools are one dialect's (namespace_test.go): the matrix's fixtures have none
	xs := []any{richRequest(), richResponse(), partial, namespaceRequest()}
	for _, r := range voiceRequests() {
		xs = append(xs, r)
	}
	for _, x := range xs {
		allFields(reflect.TypeOf(x), want)
		setFields(reflect.ValueOf(x), got)
	}
	var missing []string
	for k := range want {
		if !got[k] {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("the fixtures set no %s", strings.Join(missing, ", "))
	}
	var acc neutral.Accumulator
	for _, e := range streamOf(richResponse()) {
		if err := acc.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	got2, _ := acc.Response()
	want2 := richResponse()
	want2.Job = nil
	if ls := ResponseLosses(want2, got2, nil); len(ls) > 0 {
		t.Errorf("the fixture's stream does not make the fixture: %v", fmt.Sprint(ls))
	}
}

func richImageRequest() *neutral.ImageRequest {
	return &neutral.ImageRequest{Model: "m", Prompt: "a cat on a mat",
		Inputs: []neutral.MediaInput{
			{Role: neutral.RoleSource, Kind: "image", Media: neutral.Media{MIMEType: "image/png", Data: []byte("\x89PNG")}},
			{Role: neutral.RoleMask, Kind: "image", Media: neutral.Media{URL: "https://example.com/mask.png"}},
			{Role: neutral.RoleReference, Kind: "image", Name: "style", Media: neutral.Media{URL: "https://example.com/style.png"},
				Extra: neutral.Extra{"openai.images_edits": {"x_weight": raw(`0.5`)}}},
		},
		N: ptr(2), Size: "1024x1024", AspectRatio: "1:1", Resolution: "1K", Quality: "high", Format: "png", Compression: ptr(80),
		Background: "transparent", Moderation: "low", PartialImages: ptr(1), Seed: ptr(int64(7)), Deliver: neutral.DeliverData,
		Stream: true, Deferred: true, User: "u-1", Extra: neutral.Extra{"openai.images_generations": {"style": raw(`"vivid"`)}}}
}

func richVideoRequest() *neutral.VideoRequest {
	return &neutral.VideoRequest{Model: "m", Operation: neutral.VideoGenerate, Prompt: "a cat walks",
		Inputs: []neutral.MediaInput{
			{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/first.png"}},
			{Role: neutral.RoleLastFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/last.png"}},
			{Role: neutral.RoleKeyframe, Kind: "image", At: ptr(2.5), Media: neutral.Media{URL: "https://example.com/k.png"}},
			{Role: neutral.RoleReference, Kind: "audio", Voice: &neutral.VoiceRef{ID: "eve", Custom: true, Provider: "xai", Site: "xai", Origin: "xai.videos"}},
		},
		Seconds: ptr(5.0), AspectRatio: "16:9", Resolution: "720p", Size: "1280x720", Audio: ptr(true), Seed: ptr(int64(7)),
		Output: &neutral.Media{URL: "s3://bucket/out/"}, User: "u-1", Extra: neutral.Extra{"xai.videos": {"x_mode": raw(`"fun"`)}}}
}

// autoVideoRequest leaves the length to the model (Ark's sample edit_request.json takes it through the
// matrix, as duration -1).
func autoVideoRequest() *neutral.VideoRequest {
	return &neutral.VideoRequest{Model: "m", Prompt: "a cat walks", AutoSeconds: true}
}

// Every field of the neutral media request types is set in their fixtures (the media answers are the
// codecs' own samples).
func TestMediaFixturesSetEveryField(t *testing.T) {
	want, got := map[string]bool{}, map[string]bool{}
	for _, x := range []any{richImageRequest(), richVideoRequest(), autoVideoRequest()} {
		allFields(reflect.TypeOf(x), want)
		setFields(reflect.ValueOf(x), got)
	}
	var missing []string
	for k := range want {
		if !got[k] && !strings.HasPrefix(k, "Media.") {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("the fixtures set no %s", strings.Join(missing, ", "))
	}
}
