package wire

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

func embeddingModel() *catalog.Model {
	return &catalog.Model{ID: "emb", Dialect: "test.embeddings",
		Modalities: &catalog.Modalities{Input: []string{"text", "image"}},
		Embedding: &catalog.Embedding{
			Dimensions:         &catalog.EmbeddingDimensions{Values: []int{256, 1024}},
			VectorTypes:        []string{"float", "int8"},
			Packings:           []string{"json"},
			MaxInputs:          ptrTo(2),
			MaxInputCharacters: ptrTo(10),
			MaxParts:           map[string]int{"image": 1},
			TokenInputs:        ptrTo(false),
			Purposes:           []catalog.EmbeddingPurpose{{Word: "query", Value: "RETRIEVAL_QUERY"}},
			PurposePrefixes:    []catalog.PurposePrefix{{Word: "document", Template: "title: {title} | text: {content}"}},
			Truncation:         &catalog.Truncation{Values: []string{"none", "end"}, Default: "none"},
			Normalized:         "always",
			Instructions:       &catalog.TextInstructions{MaxCharacters: ptrTo(0)},
		},
	}
}

func text(s string) neutral.Part { return neutral.Part{Type: neutral.PartText, Text: s} }

func image() neutral.Part {
	return neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{URL: "https://x/a.png"}}
}

func checkEmbedding(r *neutral.EmbeddingRequest, m *catalog.Model) *Diagnosis {
	d := &Diagnosis{Check: true}
	CheckEmbedding("test.embeddings", r, EncodeOptions{Model: m}, d)
	return d
}

// Every model-scope row of the embeddings table.
func TestCheckEmbeddingTable(t *testing.T) {
	m := embeddingModel()
	r := &neutral.EmbeddingRequest{
		Inputs: []neutral.EmbeddingInput{
			{Parts: []neutral.Part{text("more than ten characters")}},
			{Parts: []neutral.Part{image(), image(), {Type: neutral.PartAudio, Media: &neutral.Media{URL: "https://x/a.wav"}}}},
			{Tokens: []int{1, 2}},
		},
		Dimensions: ptrTo(512), Types: []neutral.VectorType{neutral.VectorFloat, neutral.VectorBinary}, Packing: neutral.PackBase64,
		Purpose: "classification", Truncate: "start", Normalize: ptrTo(false), Instructions: "x",
	}
	d := checkEmbedding(r, m)
	want(t, d, "inputs", "count_over_limit", OverLimit, ScopeModel)
	want(t, d, "inputs[0]", "prompt_too_long", OverLimit, ScopeModel)
	want(t, d, "inputs[1].parts", "count_over_limit", OverLimit, ScopeModel)
	want(t, d, "inputs[1].parts[2]", "input_unsupported", Unsupported, ScopeModel, "remove:removes_input")
	want(t, d, "inputs[2].tokens", "input_unsupported", Unsupported, ScopeModel, "remove:removes_input")
	is := want(t, d, "dimensions", "value_unsupported", Unsupported, ScopeModel, "remove:changes_output_format", "set:changes_output_format")
	if string(is.Actions[1].Edits[0].After) != "1024" {
		t.Errorf("next larger: %s", is.Actions[1].Edits[0].After)
	}
	want(t, d, "types[1]", "value_unsupported", Unsupported, ScopeModel, "remove:changes_output_format")
	want(t, d, "packing", "value_unsupported", Unsupported, ScopeModel, "remove:changes_output_format")
	want(t, d, "purpose", "value_unsupported", Unsupported, ScopeModel, "remove:removes_setting")
	want(t, d, "truncate", "value_unsupported", Unsupported, ScopeModel, "remove:removes_setting")
	want(t, d, "normalize", "value_unsupported", Unsupported, ScopeModel, "remove:changes_output_format")
	want(t, d, "instructions", "field_unsupported", Unsupported, ScopeModel, "remove:changes_generation_control")

	// no truncation asked: set truncate end
	d = checkEmbedding(&neutral.EmbeddingRequest{Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{text("more than ten characters")}}}}, m)
	is = want(t, d, "inputs[0]", "prompt_too_long", OverLimit, ScopeModel, "set:removes_input")
	if is.Actions[0].Edits[0].Path != "truncate" || string(is.Actions[0].Edits[0].After) != `"end"` {
		t.Errorf("truncate: %+v", is.Actions[0].Edits)
	}
	// a range: below it, set its minimum
	m.Embedding.Dimensions, m.Embedding.DimensionsRange = nil, &catalog.Range{Min: "128", Max: "3072"}
	d = checkEmbedding(&neutral.EmbeddingRequest{Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{text("a")}}}, Dimensions: ptrTo(64)}, m)
	is = want(t, d, "dimensions", "value_unsupported", Unsupported, ScopeModel, "remove:changes_output_format", "set:changes_output_format")
	if string(is.Actions[1].Edits[0].After) != "128" {
		t.Errorf("range minimum: %s", is.Actions[1].Edits[0].After)
	}
	// within every fact
	ok := &neutral.EmbeddingRequest{Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{text("short")}}, {Parts: []neutral.Part{image()}}},
		Purpose: "query", Types: []neutral.VectorType{neutral.VectorInt8}}
	if d := checkEmbedding(ok, embeddingModel()); len(d.Issues) != 0 {
		t.Errorf("within the facts: %v", codes(d))
	}
}

// A purpose the publisher prints a prefix for: as_prefix writes it into each input's text, the title
// taken into it, and removes the purpose; it is not offered where an input lacks the title the template
// names.
func TestEmbeddingAsPrefix(t *testing.T) {
	m := embeddingModel()
	r := &neutral.EmbeddingRequest{Purpose: "document", Inputs: []neutral.EmbeddingInput{
		{Title: "T1", Parts: []neutral.Part{text("one")}}, {Title: "T2", Parts: []neutral.Part{text("two")}}}}
	before, _ := json.Marshal(r)
	d := checkEmbedding(r, m)
	is := want(t, d, "purpose", "value_unsupported", Unsupported, ScopeModel, "as_prefix:changes_representation", "remove:removes_setting")
	out, err := ApplyEdits(r, is.Actions[0].Edits)
	if err != nil {
		t.Fatal(err)
	}
	if out.Purpose != "" || out.Inputs[0].Parts[0].Text != "title: T1 | text: one" || out.Inputs[1].Parts[0].Text != "title: T2 | text: two" ||
		out.Inputs[0].Title != "" {
		t.Errorf("as_prefix: %+v", out)
	}
	if after, _ := json.Marshal(r); string(after) != string(before) {
		t.Error("Apply changed the request")
	}
	r.Inputs[1].Title = ""
	d = checkEmbedding(r, m)
	want(t, d, "purpose", "value_unsupported", Unsupported, ScopeModel, "remove:removes_setting")
}

// The dialect-scope split: a fused input becomes one input per part, in place, the others kept.
func TestInputPartsSplit(t *testing.T) {
	r := &neutral.EmbeddingRequest{Inputs: []neutral.EmbeddingInput{
		{Parts: []neutral.Part{text("a")}},
		{Title: "t", Parts: []neutral.Part{text("b"), image()}},
		{Parts: []neutral.Part{text("c")}},
	}}
	is := InputPartsUnrepresentable(r, 1, "one part per input")
	if is.Code != "input_parts_unrepresentable" || is.Kind != Unrepresentable || is.Scope != ScopeDialect || len(is.Actions) != 1 ||
		is.Actions[0].Key != "split" || is.Actions[0].Impact != ImpactChangesOutputCount {
		t.Fatalf("issue: %+v", is)
	}
	out, err := ApplyEdits(r, is.Actions[0].Edits)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, in := range out.Inputs {
		s := in.Title + ":"
		for _, p := range in.Parts {
			s += string(p.Type)
		}
		got = append(got, s)
	}
	if strings.Join(got, " ") != ":text t:text t:image :text" || len(r.Inputs) != 3 {
		t.Errorf("split: %v", got)
	}
	if is := InputsUnrepresentable("one input per request"); is.Code != "inputs_unrepresentable" || is.Scope != ScopeDialect || len(is.Actions) != 0 {
		t.Errorf("inputs: %+v", is)
	}
}

// Checking 2048 inputs allocates nothing per input.
func TestCheckEmbeddingAllocs(t *testing.T) {
	m := embeddingModel()
	m.Embedding.MaxInputs = ptrTo(4096)
	r := &neutral.EmbeddingRequest{Inputs: make([]neutral.EmbeddingInput, 2048)}
	for i := range r.Inputs {
		r.Inputs[i].Parts = []neutral.Part{text("short")}
	}
	d := &Diagnosis{Check: true}
	n := testing.AllocsPerRun(10, func() {
		d.Issues, d.Notes = d.Issues[:0], d.Notes[:0]
		CheckEmbedding("test.embeddings", r, EncodeOptions{Model: m}, d)
	})
	if testing.Short() {
		return
	}
	if n > 40 {
		t.Errorf("a check of 2048 inputs allocates %v times", n)
	}
}

// Input modalities that depend on the operation (Marengo: video in the asynchronous job only): a
// constraint on modalities.input.video with a condition on operation; a synchronous request with a video
// part is refused the part, the deferred one takes it.
func TestEmbeddingModalityByOperation(t *testing.T) {
	m := embeddingModel()
	m.Modalities.Input = append(m.Modalities.Input, "video")
	m.Constraints = []catalog.Constraint{{Target: "modalities.input.video", Effect: "unavailable",
		When: []catalog.Condition{{Attr: "operation", Op: "is", String: "invoke"}}, Sources: []catalog.Source{{Ref: "marengo"}}}}
	video := neutral.Part{Type: neutral.PartVideo, Media: &neutral.Media{URL: "s3://b/v.mp4"}}
	r := &neutral.EmbeddingRequest{Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{video}}, {Parts: []neutral.Part{video}}}}
	d := checkEmbedding(r, m)
	n := 0
	for _, is := range d.Issues {
		if is.Code == "input_unavailable" {
			n++
			if is.Kind != Unsupported || is.Source.Ref != "marengo" || len(is.Actions) != 1 {
				t.Errorf("%+v", is)
			}
		}
	}
	if n != 2 {
		t.Errorf("%d input_unavailable issues (one per video part): %v", n, codes(d))
	}
	r.Deferred = true
	if d := checkEmbedding(r, m); hasCode(d, "input_unavailable") {
		t.Errorf("a job takes video: %v", codes(d))
	}
}
