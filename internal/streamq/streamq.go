// Package streamq is the event queue the stream decoders share: events waiting for Next, each with the
// wire event that produced it.
package streamq

import (
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Queue holds decoded events in order. Set Cur to the wire event being handled before emitting the
// events it produces; set it to the zero value for events made up without one.
type Queue struct {
	Cur    wire.RawEvent
	events []neutral.Event
	raws   []wire.RawEvent
	last   wire.RawEvent
}

// Emit adds an event produced by Cur.
func (q *Queue) Emit(e neutral.Event) {
	q.events = append(q.events, e)
	q.raws = append(q.raws, q.Cur)
}

// Len is the number of events waiting.
func (q *Queue) Len() int { return len(q.events) }

// Pop removes the first event; Raw then returns the wire event that produced it.
func (q *Queue) Pop() neutral.Event {
	e := q.events[0]
	q.last = q.raws[0]
	q.events, q.raws = q.events[1:], q.raws[1:]
	return e
}

// Raw is the wire event of the event Pop returned last.
func (q *Queue) Raw() wire.RawEvent { return q.last }
