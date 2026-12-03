package dialect

import (
	"fmt"
	"net/http"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// DecodeJobStart reads, of a 2xx answer starting a job (a video generation), only what it says of the
// job: its id (an error where the answer has none, or not a string) and its status, the dialect's word
// in Detail and the neutral one where the dialect names it so. The rest of the answer is not read: a
// member the start does not need that DecodeResponse would refuse (a status it does not know, an output
// or usage not as it reads them) keeps nothing from the id. A dialect that runs no jobs fails with an
// error wrapping errors.ErrUnsupported.
func (a *API[Req, Resp, E]) DecodeJobStart(h http.Header, body []byte) (*neutral.Job, error) {
	s, ok := a.codec.(wire.JobStarts)
	if !ok {
		return nil, unsupported(a.info.name, "reading a job's start apart from the answer")
	}
	j, err := s.JobStart(body)
	if err != nil {
		return nil, fmt.Errorf("%s: decoding the job's start: %w", a.info.name, err)
	}
	return j, nil
}
