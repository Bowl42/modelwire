package apierror

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// mapDecode is decode as it read bodies through encoding/json maps, before it scanned them: the reading
// the scan must give, member for member.
func mapDecode(origin string, status int, body []byte) *neutral.Error {
	e := &neutral.Error{Status: status, Origin: origin}
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil || top == nil {
		e.Message = string(body)
		return Classify(e)
	}
	switch raw := top["error"]; {
	case len(raw) > 0 && raw[0] == '{':
		mapKeep(e, body, wire.BodyMember, "error")
		mapObject(e, raw)
	case len(raw) > 0 && raw[0] == '"':
		mapKeep(e, body, wire.BodyMember, "error")
		_ = json.Unmarshal(raw, &e.Message)
	case top["detail"] != nil:
		mapKeep(e, body, wire.BodyMember)
		var s string
		if json.Unmarshal(top["detail"], &s) == nil {
			e.Message = s
		} else {
			e.Message = string(top["detail"])
		}
	case top["message"] != nil:
		mapObject(e, body)
	default:
		e.Message = string(body)
	}
	return Classify(e)
}

func mapObject(e *neutral.Error, raw json.RawMessage) {
	var o map[string]json.RawMessage
	if json.Unmarshal(raw, &o) != nil {
		e.Message = string(raw)
		return
	}
	_ = json.Unmarshal(o["message"], &e.Message)
	_ = json.Unmarshal(o["type"], &e.Type)
	known := []string{"message", "type"}
	for _, f := range []struct {
		name string
		to   *string
	}{{"code", &e.Code}, {"param", &e.Param}} {
		v, ok := o[f.name]
		if !ok {
			continue
		}
		var s string
		var n json.Number
		switch {
		case json.Unmarshal(v, &s) == nil:
			*f.to = s
		case json.Unmarshal(v, &n) == nil:
			*f.to = n.String()
		default:
			*f.to = ""
		}
		if string(v) == "null" || len(v) > 0 && v[0] == '"' {
			known = append(known, f.name)
		}
	}
	mapKeep(e, raw, "", known...)
}

func mapKeep(e *neutral.Error, obj []byte, prefix string, known ...string) {
	var m map[string]json.RawMessage
	if json.Unmarshal(obj, &m) != nil {
		return
	}
	for k, v := range m {
		skip := false
		for _, x := range known {
			skip = skip || x == k
		}
		if !skip {
			e.Extra.Set(e.Origin, prefix+k, append(json.RawMessage(nil), v...))
		}
	}
}

// The scan reads every body as the maps did: the message, type, code and param, the members kept, the
// classification; malformed bodies, names twice, escapes and invalid UTF-8 alike.
func TestDecodeScansAsMapsRead(t *testing.T) {
	for _, body := range []string{
		`{"error":{"message":"rate limit"}}`,
		`{"error":{"message":"rate limit","type":"rate_limit_error","code":"rate_limit_exceeded","param":null}}`,
		`{"error":{"message":"m","code":429,"metadata":{"provider_code":429,"raw":"x"}},"user_id":"u"}`,
		`{"error":{"message":"m","code":402,"metadata":{"limit_source":"openrouter_credits"}}}`,
		`{"error":{"message":"m","type":"usage_limit_reached","resets_at":0}}`,
		`{"error":{"message":"blocked","code":"moderation_blocked","moderation_details":{"categories":["a","b"]}}}`,
		`{"error":{"message":"first","message":"second","type":"t","type":"u"}}`,
		`{"error":"plain","error":{"message":"object after"}}`,
		`{"error":{"message":"x"},"error":"string after"}`,
		`{"error":"just a string","request_id":"r"}`,
		`{"detail":"not found"}`,
		`{"detail":null}`,
		`{"detail":[{"loc":["body"],"msg":"field required"}]}`,
		`{"message":"top level","code":"E1"}`,
		`{"message":null}`,
		`{"error":{"m\u0065ssage":"escaped key","c\u006fde":"k"}}`,
		`{"error":{"message":"esc\u00e9 \"q\""}}`,
		"{\"error\":{\"message\":\"bad \xff utf8\",\"x\xfe\":1}}",
		`{"error":{"message":5,"type":true,"code":-1.5e3,"param":["p"]}}`,
		`{"error":{"message":"m"},"trailing":}`,
		`{"error":{}}`, `{}`, `null`, ` null `, `[]`, `"text"`, `not json`, ``, `  {"error":{"message":"spaced"}}  `,
		`{"error":{"message":"m","code":"InvalidParameter.x"}}`,
		`{"error":{"message":"m","type":"bad_response_status_code"}}`,
	} {
		for _, status := range []int{0, 400, 429, 500} {
			want, got := mapDecode("o", status, []byte(body)), decode("o", status, []byte(body))
			if !reflect.DeepEqual(want, got) {
				t.Errorf("%d %s:\n got %+v\nwant %+v", status, body, got, want)
			}
			// an error object on its own (a stream's error event), null too
			wantO := &neutral.Error{Status: status, Origin: "o"}
			mapObject(wantO, []byte(body))
			gotO := &neutral.Error{Status: status, Origin: "o"}
			object(gotO, []byte(body))
			if !reflect.DeepEqual(Classify(wantO), Classify(gotO)) {
				t.Errorf("object %d %s:\n got %+v\nwant %+v", status, body, gotO, wantO)
			}
		}
	}
}
