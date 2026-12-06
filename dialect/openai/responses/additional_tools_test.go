package responses

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
)

func TestAdditionalToolsAreDeclarationsNotMessages(t *testing.T) {
	body := `{"model":"synthetic","tools":[{"type":"function","name":"first","parameters":{"type":"object"}}],"input":[
 {"type":"additional_tools","role":"developer","tools":[{"type":"namespace","name":"helpers","tools":[{"type":"custom","name":"run","description":"Run synthetic input"}]}]},
 {"type":"message","role":"user","content":"run it","tools":{"synthetic":true}},
 {"type":"additional_tools","role":"developer","tools":[{"type":"function","name":"last","parameters":{"type":"object"}}]},
 {"type":"custom_tool_call","call_id":"call_synthetic","namespace":"helpers","name":"run","input":"synthetic input"},
 {"type":"custom_tool_call_output","call_id":"call_synthetic","output":"synthetic result"}]}`
	request, err := codecOf(t).DecodeRequest(&wire.Inbound{Body: []byte(body)})
	if err != nil {
		t.Fatal(err)
	}
	if len(request.Tools) != 3 || request.Tools[0].Name != "first" || request.Tools[1].Name != "helpers" || len(request.Tools[1].Tools) != 1 || request.Tools[1].Tools[0].Name != "run" || !request.Tools[1].Tools[0].Freeform || request.Tools[2].Name != "last" {
		t.Fatalf("tool declarations: %+v", request.Tools)
	}
	if len(request.System) != 0 || len(request.Messages) != 3 || request.Messages[0].Parts[0].Text != "run it" || request.Messages[1].Parts[0].ToolCall.Name != "run" || request.Messages[2].Parts[0].ToolResult == nil {
		t.Fatalf("declarations entered the conversation: %+v", request)
	}
}

func TestAdditionalToolsRejectInvalidDeclarations(t *testing.T) {
	for _, body := range []string{
		`{"input":[{"type":"additional_tools","role":"user","tools":[]}]}`,
		`{"input":[{"type":"additional_tools","role":"developer","tools":{}}]}`,
		`{"tools":[{"type":"function","name":"first"}],"input":[{"type":"additional_tools","role":"developer","tools":[` + strings.Repeat(`{"type":"function","name":"f"},`, maxAdditionalTools-1) + `{"type":"function","name":"f"}]}]}`,
	} {
		if _, err := codecOf(t).DecodeRequest(&wire.Inbound{Body: []byte(body)}); err == nil {
			t.Fatal("accepted invalid declaration")
		}
	}
}
