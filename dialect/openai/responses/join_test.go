package responses

import (
	"bytes"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Instructions are one text: several system texts are an issue whose join action makes the request say
// what is sent, as every codec reports joined texts.
func TestInstructionsJoined(t *testing.T) {
	r := &neutral.Request{Model: "m", System: []neutral.Part{{Type: neutral.PartText, Text: "Be brief."}, {Type: neutral.PartText, Text: "Answer in French."}},
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}}}}
	w, d := dialecttest.Encode(t, codecOf(t), r, wire.EncodeOptions{})
	if !dialecttest.Has(d, "system[1]", "text_joined") || len(d.Notes) != 0 {
		t.Fatalf("issues %v notes %v", d.Issues, d.Notes)
	}
	is := d.Issues[0]
	if is.Kind != wire.Unrepresentable || is.Actions[0].Key != "join" || is.Actions[0].Impact != wire.ImpactChangesRepresentation {
		t.Errorf("issue %+v", is)
	}
	if !bytes.Contains(w.Body.Flat(), []byte(`"instructions":"Be brief.\n\nAnswer in French."`)) {
		t.Errorf("body %s", w.Body.Flat())
	}
}
