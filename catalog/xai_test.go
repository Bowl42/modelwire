package catalog

import "testing"

func TestXAIDialectLifecycle(t *testing.T) {
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := c.Model("grok-4.7")
	if !ok {
		t.Fatal("grok-4.7 missing")
	}
	if m.Serves("openai.chat_completions") {
		chat, err := m.For("openai.chat_completions")
		if err != nil {
			t.Fatal(err)
		}
		if chat.DialectLifecycle != "deprecated" {
			t.Fatalf("chat completions lifecycle %q, want deprecated", chat.DialectLifecycle)
		}
	}
	resp, err := m.For("openai.responses")
	if err != nil {
		t.Fatal(err)
	}
	if resp.DialectLifecycle != "" {
		t.Fatalf("responses lifecycle %q, want empty", resp.DialectLifecycle)
	}
}

func TestLegacyAndRegistry(t *testing.T) {
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	if Vocabulary().Meters["text_in"].Unit != "token" || Vocabulary().Tools["shell"] == "" {
		t.Fatal("registry not loaded")
	}
	m, l, ok := c.Legacy("grok-3")
	if !ok || m.ID != "grok-4.3" || l.ThinkingLevel == "" {
		t.Errorf("grok-3: %v %+v %v", m, l, ok)
	}
	if _, ok := c.Model("grok-3"); ok {
		t.Error("a legacy id is not an alias")
	}
}
