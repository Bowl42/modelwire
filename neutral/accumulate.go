package neutral

import "fmt"

// Accumulator builds a Response from stream events.
type Accumulator struct {
	resp  Response
	parts map[int]*Part
	order []int
	err   *Error
}

// Add takes the next event.
func (a *Accumulator) Add(e Event) error {
	if a.parts == nil {
		a.parts = map[int]*Part{}
	}
	switch e.Type {
	case EventStart:
		if e.Response != nil {
			a.resp.ID, a.resp.Model, a.resp.Origin = e.Response.ID, e.Response.Model, e.Response.Origin
			if e.Response.ServiceMode != "" {
				a.resp.ServiceMode = e.Response.ServiceMode
			}
			a.resp.Extra = mergeExtra(a.resp.Extra, e.Response.Extra)
		}
	case EventPartStart:
		if e.Part == nil {
			return fmt.Errorf("part_start %d without a part", e.Index)
		}
		if _, ok := a.parts[e.Index]; ok {
			return fmt.Errorf("part %d started twice", e.Index)
		}
		p := clonePart(*e.Part)
		a.parts[e.Index] = &p
		a.order = append(a.order, e.Index)
	case EventDelta:
		p, ok := a.parts[e.Index]
		if !ok {
			return fmt.Errorf("delta for part %d before its start", e.Index)
		}
		applyDelta(p, e.Delta)
	case EventPartEnd:
		p, ok := a.parts[e.Index]
		if !ok {
			return fmt.Errorf("end of part %d before its start", e.Index)
		}
		if e.Part != nil {
			*p = clonePart(*e.Part)
		}
	case EventUsage:
		if e.Usage != nil {
			u := *e.Usage
			a.resp.Usage = &u
		}
	case EventEnd:
		if e.Response != nil {
			a.resp.StopReason = e.Response.StopReason
			a.resp.StopDetail = e.Response.StopDetail
			a.resp.StopSequence = e.Response.StopSequence
			if e.Response.Usage != nil {
				u := *e.Response.Usage
				a.resp.Usage = &u
			}
			if e.Response.ServiceMode != "" {
				a.resp.ServiceMode = e.Response.ServiceMode
			}
			a.resp.Extra = mergeExtra(a.resp.Extra, e.Response.Extra)
		}
	case EventError:
		a.err = e.Error
	case EventHeartbeat:
	default:
		return fmt.Errorf("unknown event type %q", e.Type)
	}
	return nil
}

// Response returns what the events built, and the stream's error event if there was one. Its Usage is
// the last one an event reported (the last usage event's, or the end event's), Raw included: the usage
// object of the event it was last read from (Usage.Raw). Heartbeats build nothing.
func (a *Accumulator) Response() (*Response, *Error) {
	r := a.resp
	r.Parts = make([]Part, 0, len(a.order)) // no parts is an empty list, as the decoders give it
	for _, i := range a.order {
		p := *a.parts[i]
		if p.ToolCall != nil && p.ToolCall.Freeform && p.ToolCall.Input == "" && len(p.ToolCall.Arguments) > 0 {
			c := *p.ToolCall
			c.Input, c.Arguments = string(c.Arguments), nil
			p.ToolCall = &c
		}
		r.Parts = append(r.Parts, p)
	}
	return &r, a.err
}

// mergeExtra adds b's fields to a, b winning.
func mergeExtra(a, b Extra) Extra {
	for d, fs := range b {
		for k, v := range fs {
			a.Set(d, k, v)
		}
	}
	return a
}

func applyDelta(p *Part, d *Delta) {
	if d == nil {
		return
	}
	if p.Type == PartAudio {
		if d.Text != "" {
			if p.Audio == nil {
				p.Audio = &SpokenAudio{}
			}
			p.Audio.Transcript += d.Text
		}
		if m := d.Media; m != nil {
			if p.Media == nil {
				p.Media = &Media{}
			}
			p.Media.Data = append(p.Media.Data, m.Data...)
			if p.Media.MIMEType == "" {
				p.Media.MIMEType = m.MIMEType
			}
		}
		return
	}
	if d.Text != "" {
		switch p.Type {
		case PartReasoning:
			if p.Reasoning == nil {
				p.Reasoning = &Reasoning{}
			}
			p.Reasoning.Text += d.Text
		case PartToolCall:
			if p.ToolCall == nil {
				p.ToolCall = &ToolCall{}
			}
			p.ToolCall.Arguments = append(p.ToolCall.Arguments, d.Text...)
		case PartServerToolCall:
			if p.ServerToolCall == nil {
				p.ServerToolCall = &ServerToolCall{}
			}
			p.ServerToolCall.Input = append(p.ServerToolCall.Input, d.Text...)
		default:
			p.Text += d.Text
		}
	}
	if d.Signature != "" {
		p.Signature = d.Signature
	}
	if d.Encrypted != "" {
		if p.Reasoning == nil {
			p.Reasoning = &Reasoning{}
		}
		p.Reasoning.Encrypted = d.Encrypted
	}
	if d.Citation != nil {
		p.Citations = append(p.Citations, *d.Citation)
	}
}

func clonePart(p Part) Part {
	if p.ToolCall != nil {
		c := *p.ToolCall
		c.Arguments = append([]byte(nil), c.Arguments...)
		p.ToolCall = &c
	}
	if p.ServerToolCall != nil {
		c := *p.ServerToolCall
		c.Input = append([]byte(nil), c.Input...)
		p.ServerToolCall = &c
	}
	if p.Reasoning != nil {
		c := *p.Reasoning
		p.Reasoning = &c
	}
	p.Citations = append([]Citation(nil), p.Citations...)
	if p.Audio != nil {
		c := *p.Audio
		c.Words = append([]Word(nil), c.Words...)
		p.Audio = &c
	}
	if p.Media != nil && p.Type == PartAudio {
		c := *p.Media
		c.Data = append([]byte(nil), c.Data...)
		p.Media = &c
	}
	return p
}
