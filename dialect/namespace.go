package dialect

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Namespace tools (neutral.Tool.Tools) are OpenAI Responses' own: a dialect whose codec does not carry
// them (wire.NamespaceTools) has them reported here, the same way for every dialect.

// Loss codes of a namespace a dialect has no place for.
const (
	LossNamespace = "namespace_unrepresentable"
	// LossToolCallNamespace: a tool call's or result's namespace (ToolCall.Namespace,
	// ToolResult.Namespace) is left out.
	LossToolCallNamespace = "tool_call_namespace"
)

// carriesNamespaces reports whether a codec carries namespace tools.
func carriesNamespaces(codec any) bool {
	_, ok := codec.(wire.NamespaceTools)
	return ok
}

// namespaceIssues reports, for a chat request of a dialect without namespaces (or the chat request a
// token count holds, under request.), each namespace tool as unrepresentable at its place, with the action
// that flattens it there (its tools inserted in its place, tools of their own) where no tool of the
// request has the name of one of them, and the action that removes it; and the namespace a call or
// result in the conversation names, which goes.
func namespaceIssues(codec any, req any, d *wire.Diagnosis) {
	if carriesNamespaces(codec) {
		return
	}
	switch r := req.(type) {
	case *neutral.Request:
		chatNamespaceIssues(r, "", d)
	case *neutral.CountTokensRequest:
		if r.Request != nil {
			chatNamespaceIssues(r.Request, "request.", d)
		}
	}
}

func chatNamespaceIssues(r *neutral.Request, prefix string, d *wire.Diagnosis) {
	// what the dialect's own check said of a namespace tool, which it reads as a tool of its own, is
	// of no tool the request has: the namespace's issue is the one of its place
	var ns []string
	for i, t := range r.Tools {
		if t.Tools != nil {
			ns = append(ns, fmt.Sprintf("%stools[%d]", prefix, i))
		}
	}
	if len(ns) > 0 {
		keep := d.Issues[:0]
		for _, is := range d.Issues {
			if !within(is.Path, ns) {
				keep = append(keep, is)
			}
		}
		d.Issues = keep
	}
	names := map[string]int{} // the tools the request would have flattened, by name
	for _, t := range r.Tools {
		if t.Tools == nil {
			names[t.Name]++
			continue
		}
		for _, c := range t.Tools {
			names[c.Name]++
		}
	}
	for i, t := range r.Tools {
		if t.Tools == nil {
			continue
		}
		at := fmt.Sprintf("%stools[%d]", prefix, i)
		is := wire.Issue{Code: LossNamespace, Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: at}
		clash := ""
		for _, c := range t.Tools {
			if names[c.Name] > 1 {
				clash = c.Name
			}
		}
		lost := lostOf(t)
		// removing the namespace removes its tools: a tool choice that names one of them goes too
		remove := wire.Remove(wire.ImpactRemovesTool, at)
		if c := r.ToolChoice; c != nil && c.Mode == neutral.ToolNamed && hasTool(t.Tools, c.Name) && !namedElsewhere(r.Tools, i, c.Name) {
			remove.Edits = append(remove.Edits, wire.Edit{Path: prefix + "tool_choice", Op: wire.OpRemove})
		}
		if clash == "" {
			flatten := wire.Action{Key: "flatten_namespace", Impact: wire.ImpactChangesRepresentation}
			for _, c := range t.Tools {
				raw, err := json.Marshal(c)
				if err != nil {
					continue
				}
				flatten.Edits = append(flatten.Edits, wire.Edit{Path: at, Op: wire.OpInsert, After: raw})
			}
			flatten.Edits = append(flatten.Edits, wire.Edit{Path: at, Op: wire.OpRemove})
			is.Message = fmt.Sprintf("the dialect has no namespace tools: flattened, namespace %s's tools are tools of their own, %s lost", t.Name, lost)
			is.Actions = []wire.Action{flatten, remove}
		} else {
			// two tools of one name would be told apart by their namespaces only, which go
			is.Message = fmt.Sprintf("the dialect has no namespace tools, and namespace %s's tool %s has the name of another tool of the request: it cannot be flattened", t.Name, clash)
			is.Actions = []wire.Action{remove}
		}
		d.Add(is)
	}
	if c := r.ToolChoice; c != nil && c.Mode == neutral.ToolNamed && namesNamespace(r.Tools, c.Name) {
		d.Add(wire.Unrep(LossNamespace, prefix+"tool_choice", wire.ImpactChangesGenerationControl,
			"the tool choice names namespace %s, which the dialect has no place for", c.Name))
	}
	for i, m := range r.Messages {
		for j, p := range m.Parts {
			switch {
			case p.ToolCall != nil && p.ToolCall.Namespace != "":
				d.Add(wire.Unrep(LossToolCallNamespace, fmt.Sprintf("%smessages[%d].parts[%d].tool_call.namespace", prefix, i, j), wire.ImpactRemovesMetadata,
					"the dialect's tool calls name no namespace"))
			case p.ToolResult != nil && p.ToolResult.Namespace != "":
				d.Add(wire.Unrep(LossToolCallNamespace, fmt.Sprintf("%smessages[%d].parts[%d].tool_result.namespace", prefix, i, j), wire.ImpactRemovesMetadata,
					"the dialect's tool results name no namespace"))
			}
		}
	}
}

// lostOf says what of a namespace its flattening loses: its name and description, and whatever else it
// has of its own (which a tool of its own would carry).
func lostOf(t neutral.Tool) string {
	lost := []string{"name", "description"}
	for _, f := range []struct {
		name string
		set  bool
	}{{"cache breakpoint", t.Cache != nil}, {"parameters", len(t.Parameters) > 0}, {"strict", t.Strict != nil},
		{"freeform", t.Freeform}, {"grammar", t.Grammar != nil}, {"built-in", t.Builtin != ""}, {"config", t.Config != nil},
		{"raw form", t.Raw != nil}, {"settings of its own (extra)", len(t.Extra) > 0}} {
		if f.set {
			lost = append(lost, f.name)
		}
	}
	return "its " + strings.Join(lost, ", ")
}

// hasTool reports whether a tool of tools is named name.
func hasTool(tools []neutral.Tool, name string) bool {
	for _, t := range tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

// namedElsewhere reports whether a tool other than the namespace at i (or one of its tools) is named name.
func namedElsewhere(tools []neutral.Tool, i int, name string) bool {
	for j, t := range tools {
		if j == i {
			continue
		}
		if t.Tools == nil && t.Name == name || hasTool(t.Tools, name) {
			return true
		}
	}
	return false
}

// within reports whether path is one of places or inside one of them.
func within(path string, places []string) bool {
	for _, p := range places {
		if path == p || strings.HasPrefix(path, p+".") || strings.HasPrefix(path, p+"[") {
			return true
		}
	}
	return false
}

// namesNamespace reports whether name is a namespace's (and no tool of its own has it): a tool choice that
// names it names no tool.
func namesNamespace(tools []neutral.Tool, name string) bool {
	ns := false
	for _, t := range tools {
		switch {
		case t.Tools != nil && t.Name == name:
			ns = true
		case t.Tools == nil && t.Name == name:
			return false
		}
		for _, c := range t.Tools {
			if c.Name == name {
				return false
			}
		}
	}
	return ns
}

// namespaceLosses reports, to o, the namespaces a response's tool calls name that a dialect without
// namespaces leaves out.
func namespaceLosses(codec any, resp any, o wire.ResponseOptions) {
	r, ok := resp.(*neutral.Response)
	if !ok || carriesNamespaces(codec) {
		return
	}
	for i, p := range r.Parts {
		if p.ToolCall != nil && p.ToolCall.Namespace != "" {
			o.Lost(LossToolCallNamespace, fmt.Sprintf("parts[%d].tool_call.namespace", i), "the dialect's tool calls name no namespace")
		}
	}
}

// eventNamespaceLoss is the loss of the namespace a stream event's tool call names (its start or its end,
// which carries the whole part), for a dialect without namespaces; nil where it names none. The writer
// reports it once a part.
func eventNamespaceLoss(e any) *wire.Issue {
	ev, ok := e.(neutral.Event)
	if !ok {
		if p, isPtr := e.(*neutral.Event); isPtr && p != nil {
			ev, ok = *p, true
		}
	}
	if !ok || ev.Part == nil || ev.Part.ToolCall == nil || ev.Part.ToolCall.Namespace == "" {
		return nil
	}
	return &wire.Issue{Code: LossToolCallNamespace, Kind: wire.Unrepresentable, Scope: wire.ScopeDialect,
		Path: fmt.Sprintf("parts[%d].tool_call.namespace", ev.Index), Message: "the dialect's tool calls name no namespace"}
}
