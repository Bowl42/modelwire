package dialect

import (
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// videoIssues reports, for a video request, what every video dialect reports the same way
// (wire.VideoIssues: a length left to the model).
func videoIssues(codec any, req any, d *wire.Diagnosis) {
	if r, ok := req.(*neutral.VideoRequest); ok {
		wire.VideoIssues(codec, r, d)
	}
}
