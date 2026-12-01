package dialect_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/ark/tasks"
	"github.com/Bowl42/modelwire/dialect/kling/videos"
	"github.com/Bowl42/modelwire/neutral"
)

// A length left to the model (AutoSeconds) is duration -1 where the API takes it (Ark, OpenRouter), and
// read back so; on an API that does not, it is refused as NewRequest refuses what has no place, with the
// action that leaves the model's default length; set with a length too, it is a conflict.
func TestAutoSeconds(t *testing.T) {
	auto := &neutral.VideoRequest{Model: "doubao-seedance-2-0", Prompt: "p", AutoSeconds: true}
	req, _, err := tasks.Tasks.NewRequest(context.Background(), auto, dialect.WithBaseURL("https://ark.example/api/v3"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(req.Body)
	var body map[string]json.RawMessage
	if err := json.Unmarshal(b, &body); err != nil || string(body["duration"]) != "-1" {
		t.Fatalf("%s %v", b, err)
	}
	in, err := tasks.Tasks.Inbound(httptest.NewRequest(http.MethodPost, "/api/v3/contents/generations/tasks", strings.NewReader(string(b))))
	if err != nil {
		t.Fatal(err)
	}
	back, err := in.Decode()
	if err != nil || !back.AutoSeconds || back.Seconds != nil || back.Extra.Of(tasks.Name)["duration"] != nil {
		t.Fatalf("%+v %v", back, err)
	}

	var ie *dialect.IssueError
	if _, _, err := videos.Videos.NewRequest(context.Background(), auto, dialect.WithBaseURL("https://kling.example")); !errors.As(err, &ie) ||
		ie.Issues[0].Path != "auto_seconds" || ie.Issues[0].Actions[0].Key != "remove" {
		t.Fatalf("kling: %v", err)
	}

	s := 5.0
	both := &neutral.VideoRequest{Model: "m", Prompt: "p", AutoSeconds: true, Seconds: &s}
	c, err := tasks.Tasks.Check(dialect.NewSnapshot(both))
	if err != nil {
		t.Fatal(err)
	}
	conflict := false
	for _, is := range c.Issues() {
		conflict = conflict || is.Code == "seconds_conflict" && len(is.Actions) == 2
	}
	if !conflict {
		t.Errorf("conflict: %+v", c.Issues())
	}

	// a model whose facts say it does not choose the length itself
	no := false
	m := &catalog.Model{ID: "fixed", Dialect: tasks.Name, Video: &catalog.Video{AutoDuration: &no}}
	c, err = tasks.Tasks.Check(dialect.NewSnapshot(auto), dialect.WithModel(m))
	if err != nil {
		t.Fatal(err)
	}
	model := false
	for _, is := range c.Issues() {
		model = model || is.Path == "auto_seconds" && is.Scope == dialect.ScopeModel && is.Source.Fact == "video.auto_duration"
	}
	if !model {
		t.Errorf("model: %+v", c.Issues())
	}

	// a model whose duration values are listed without -1
	listed := &catalog.Model{ID: "listed", Dialect: tasks.Name, Parameters: []catalog.Parameter{{Name: "duration", Values: []string{"5", "10"}}}}
	c, err = tasks.Tasks.Check(dialect.NewSnapshot(auto), dialect.WithModel(listed))
	if err != nil {
		t.Fatal(err)
	}
	model = false
	for _, is := range c.Issues() {
		model = model || is.Path == "auto_seconds" && is.Source.Fact == "parameters.duration"
	}
	if !model {
		t.Errorf("listed: %+v", c.Issues())
	}

	// the conflict refuses a request (the dialect's rule), its actions told apart, and applied
	if _, _, err := tasks.Tasks.NewRequest(context.Background(), both, dialect.WithBaseURL("https://ark.example/api/v3")); !errors.As(err, &ie) {
		t.Errorf("conflict rendered: %v", err)
	}
	c, _ = tasks.Tasks.Check(dialect.NewSnapshot(both))
	var keys []string
	for _, is := range c.Issues() {
		if is.Code == "seconds_conflict" {
			for _, a := range is.Actions {
				keys = append(keys, a.Key)
			}
		}
	}
	if strings.Join(keys, ",") != "remove_auto,remove_seconds" {
		t.Errorf("keys %v", keys)
	}
	fixed, err := c.Apply(dialect.FirstActions(c.Issues())...)
	if err != nil || fixed.AutoSeconds || fixed.Seconds == nil {
		t.Errorf("applied: %+v %v", fixed, err)
	}

	// -1 written as a decimal is the same
	in, _ = tasks.Tasks.Inbound(httptest.NewRequest(http.MethodPost, "/api/v3/contents/generations/tasks", strings.NewReader(`{"model":"m","content":[{"type":"text","text":"p"}],"duration":-1.0}`)))
	if back, err := in.Decode(); err != nil || !back.AutoSeconds {
		t.Errorf("-1.0: %+v %v", back, err)
	}
}
