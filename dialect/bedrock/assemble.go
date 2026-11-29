package bedrock

import (
	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/internal/wire"
)

// messagesAssemblers assembles the Messages API's streams, whose events Claude on Bedrock's chunks carry.
var messagesAssemblers = wire.MustCodec[wire.Assemblers](anthropic.Name)

// NewAssembler starts assembling a stream of chunks into the message InvokeModel answers with
// (wire.Assemblers): the chunks' Messages API events, assembled as the Messages API's are; the invocation
// metrics message_stop carries are the stream's own and are not in the body.
func (invoke) NewAssembler() wire.Assembler { return messagesAssemblers.NewAssembler() }
