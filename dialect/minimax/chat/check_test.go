package chat

// Checking against the real catalog model: the check reports what the model's facts say against the request.

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/neutral"
)

func TestCheckCatalog(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model("MiniMax-M3.1-Flash")
	if !ok {
		t.Fatal("no MiniMax-M3.1-Flash in the catalog")
	}
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	r := &neutral.Request{Model: "MiniMax-M3.1-Flash", Thinking: &neutral.Thinking{Mode: "off"}, Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}}}
	d := &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(r, wire.EncodeOptions{Model: v}, d)
	found := false
	for _, is := range d.Issues {
		found = found || strings.HasPrefix(is.Path, "thinking")
	}
	if !found {
		t.Errorf("no issue on thinking: %v", d.Issues)
	}
}
