package writerpalmyra

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples, verbatim from model-parameters-palmyra-x4.html and -x5.html: request_object.json is the
// body of the pages' request field, request.json the native request of their code, response.json their
// response.

const model = "writer.palmyra-x5-v1:0"

func TestRequests(t *testing.T) {
	if _, err := wire.CodecOf[wire.Codec](Name); err == nil {
		t.Error("a stream codec, though AWS documents no stream format")
	}
	for _, f := range []string{"testdata/request_object.json", "testdata/request.json"} {
		body := dialecttest.Read(t, f)
		r, err := codec.DecodeRequest(&wire.Inbound{Method: "POST", Path: runtime.InvokePath(model, false), Body: body})
		if err != nil {
			t.Fatal(f, err)
		}
		if r.Model != model || r.Messages[0].Parts[0].Text == "" {
			t.Errorf("%s: %+v", f, r)
		}
		d := &wire.Diagnosis{Check: true}
		codec.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 || !wirejson.Equal(w.Body.Flat(), body) || w.Path != runtime.InvokePath(model, false) {
			t.Errorf("%s: %s %v %v", f, w.Body.Flat(), d.Issues, err)
		}
		bedrocktest.NoAllocs(t, codec, r, wire.EncodeOptions{})
	}
	if _, err := codec.DecodeRequest(&wire.Inbound{Method: "POST", Path: runtime.InvokePath(model, false),
		Body: []byte(`{"model":"x","messages":[]}`)}); err == nil {
		t.Error("a body naming a model taken")
	}
}

func TestResponse(t *testing.T) {
	body := dialecttest.Read(t, "testdata/response.json")
	r, err := codec.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatal(err)
	}
	if r.Origin != Name || r.StopReason != neutral.StopEnd || r.Usage.InputTokens != 43 || r.Usage.OutputTokens != 143 {
		t.Errorf("%+v %+v", r, r.Usage)
	}
	// the openai.chat_completions codec writes the response in its own form (refusal and annotations
	// added, an empty tool_calls and a null prompt_tokens_details not kept); it reads back the same
	out, err := codec.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	back, err := codec.DecodeResponse(out)
	if err != nil || back.Parts[0].Text != r.Parts[0].Text || back.ID != r.ID || back.Usage.OutputTokens != 143 {
		t.Errorf("%s %v", out.Body, err)
	}
}
