package responses

import (
	"encoding/json"
	"errors"

	"github.com/Bowl42/modelwire/internal/wirejson"
)

const maxAdditionalTools = 1000

// additionalTools lifts developer tool declarations out of the input items.
// Their tools keep their order after the request's top-level tools.
func additionalTools(request wirejson.Object) error {
	var input []json.RawMessage
	if json.Unmarshal(request["input"], &input) != nil {
		return nil
	}
	var tools []json.RawMessage
	kept := make([]json.RawMessage, 0, len(input))
	changed := false
	for _, raw := range input {
		var item struct {
			Type, Role string
			Tools      json.RawMessage
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			return err
		}
		if item.Type != "additional_tools" {
			kept = append(kept, raw)
			continue
		}
		if item.Role != "developer" {
			return errors.New("additional tools must have the developer role")
		}
		if !changed {
			if raw := request["tools"]; len(raw) != 0 {
				if err := json.Unmarshal(raw, &tools); err != nil {
					return err
				}
			}
		}
		var added []json.RawMessage
		if err := json.Unmarshal(item.Tools, &added); err != nil {
			return err
		}
		if len(added) > maxAdditionalTools-len(tools) {
			return errors.New("too many tools")
		}
		tools = append(tools, added...)
		changed = true
	}
	if !changed {
		return nil
	}
	request["input"], _ = json.Marshal(kept)
	request["tools"], _ = json.Marshal(tools)
	return nil
}
