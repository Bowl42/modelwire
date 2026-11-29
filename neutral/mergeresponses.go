package neutral

// MergeResponses joins the pieces of one response given apart, as a transcript writes an assistant turn
// one content block to a line, each line the response with the turn's id: the parts of each piece in
// order, appended as they come; for every other field, the last piece's value that is not empty (a
// piece's empty stop or nil usage, as the lines before the last carry, leaves the earlier one). It does
// not tell one piece given twice from two: a line written again is the caller's to drop, by its own
// identity of lines, before merging. Usage is the last piece's whole (a transcript's lines restate the
// turn's usage so far; Merge combines reports that each count part of it). Extra merges per dialect and
// member, the later piece's winning. Nil pieces are skipped; the result is new, nil where every piece is:
// its parts a new list, but their values, its Usage and Job are the pieces' own.
func MergeResponses(rs ...*Response) *Response {
	var out *Response
	for _, r := range rs {
		if r == nil {
			continue
		}
		if out == nil {
			out = &Response{}
		}
		out.Parts = append(out.Parts, r.Parts...)
		for _, f := range [...]struct {
			to *string
			v  string
		}{
			{&out.ID, r.ID}, {&out.Model, r.Model}, {(*string)(&out.StopReason), string(r.StopReason)},
			{&out.StopDetail, r.StopDetail}, {&out.StopSequence, r.StopSequence}, {&out.ServiceMode, r.ServiceMode},
			{&out.Origin, r.Origin},
		} {
			if f.v != "" {
				*f.to = f.v
			}
		}
		if r.Usage != nil {
			out.Usage = r.Usage
		}
		if r.Job != nil {
			out.Job = r.Job
		}
		for d, members := range r.Extra {
			for k, v := range members {
				out.Extra.Set(d, k, v)
			}
		}
	}
	if out != nil && out.Parts == nil {
		out.Parts = []Part{}
	}
	return out
}
