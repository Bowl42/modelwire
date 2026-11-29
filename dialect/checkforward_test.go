package dialect_test

import (
	"errors"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/dialect/openai/embeddings"
	"github.com/Bowl42/modelwire/patch"
)

func TestCheckForward(t *testing.T) {
	if err := chat.Completions.CheckForward(true); err != nil {
		t.Fatal(err)
	}
	if err := chat.Completions.CheckForward(false); err != nil {
		t.Fatal(err)
	}
	if err := embeddings.Embeddings.CheckForward(true); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("embeddings never stream: %v", err)
	}
	bad := patch.New(patch.Set(patch.Response, "x", []byte("{")))
	if err := chat.Completions.CheckForward(false, dialect.WithPatch(bad)); err == nil || err != bad.Err() {
		t.Fatalf("the patch's error: %v", err)
	}
}
