package anthropic

import (
	"fmt"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The patterns the Messages API holds tool names and tool call ids to (checked 2026-11-27): a tool's name
// "Must match the regex ^[a-zA-Z0-9_-]{1,128}$"
// (https://platform.claude.com/docs/en/agents-and-tools/tool-use/define-tools), and a tool_use block's id
// and a tool_result block's tool_use_id the pattern ^[a-zA-Z0-9_-]+$ (the Messages API reference,
// https://platform.claude.com/docs/en/api/messages/create): idChar for wire.ToolIDs, which conforms ids
// that do not match.

// idChar reports whether c may stand in a tool name or a tool call id.
func idChar(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-'
}

// validID reports whether s matches ^[a-zA-Z0-9_-]+$.
func validID(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !idChar(s[i]) {
			return false
		}
	}
	return true
}

// checkToolNames reports a function tool whose name does not match the pattern, as Invalid, with no
// action: a new name would have to be mapped back in the answer's tool calls, which is the caller's to do.
func checkToolNames(d *wire.Diagnosis, tools []neutral.Tool) {
	for i, t := range tools {
		if t.Raw != nil || t.Builtin != "" || t.Freeform || validID(t.Name) && len(t.Name) <= 128 {
			continue
		}
		d.Add(wire.Issue{Code: "tool_name_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: fmt.Sprintf("tools[%d].name", i),
			Message: fmt.Sprintf("tool name %q does not match ^[a-zA-Z0-9_-]{1,128}$", t.Name)})
	}
}
