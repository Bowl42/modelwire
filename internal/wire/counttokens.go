package wire

import (
	"github.com/Bowl42/modelwire/neutral"
)

// CheckCountTokens checks a token-count request against the catalog model: the chat request inside it as
// the chat codec of chatDialect, which renders it, would check it (CheckChat; paths under request.), and
// the count request's own fields.
func CheckCountTokens(chatDialect string, req *neutral.CountTokensRequest, opt EncodeOptions, d *Diagnosis) {
	if opt.Model == nil || !d.Checking() {
		return
	}
	if req.Request != nil {
		sub := &Diagnosis{Check: true}
		CheckChat(chatDialect, req.Request, opt, sub)
		d.Merge("request.", sub)
	}
	f := newMediaChecker(opt, d, opt.Model.Dialect)
	f.start(nil, req.Extra)
	f.fields(map[string]mediaField{"user": {"user", req.User != ""}}, req.Extra)
}
