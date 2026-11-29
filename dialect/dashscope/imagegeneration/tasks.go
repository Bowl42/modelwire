package imagegeneration

import (
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The task API's cancel and list requests (dsapi): they are the same for every kind of task.

var (
	_ wire.Cancels = codec{}
	_ wire.Lists   = codec{}
)

func (codec) EncodeCancel(id string) *wire.Outbound { return dsapi.EncodeCancel(id) }

func (codec) DecodeCancel(w *wire.Inbound) (string, bool) { return dsapi.DecodeCancel(w) }

func (codec) DecodeCancelled(w *wire.Response) (*neutral.Cancellation, error) {
	return dsapi.DecodeCancelled(Name, w)
}

func (codec) EncodeCancelled(c *neutral.Cancellation) (*wire.Response, error) {
	return dsapi.EncodeCancelled(Name, c)
}

func (codec) EncodeList(q *neutral.JobQuery) *wire.Outbound { return dsapi.EncodeList(Name, q) }

func (codec) DecodeList(w *wire.Inbound) (*neutral.JobQuery, bool) {
	return dsapi.DecodeList(Name, w)
}

func (codec) DecodeJobs(w *wire.Response) (*neutral.JobPage, error) {
	return dsapi.DecodeJobs(Name, w)
}

func (codec) EncodeJobs(p *neutral.JobPage) (*wire.Response, error) {
	return dsapi.EncodeJobs(Name, p)
}
