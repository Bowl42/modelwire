package klwire

import (
	"encoding/json"
	"fmt"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"net/http"
	"net/url"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// The tasks API of the APIs that name the model in the path: GET tasks?task_ids={id} reads tasks by id
// (comma-separated; the codecs poll one), POST tasks lists them by cursor. Source (checked 2026-11-18):
// https://kling.ai/document-api/api/video/4-0/text-to-video (Query Task sections).

// TasksPath is the path of the tasks API, relative to https://api-singapore.klingai.com.
const TasksPath = "tasks"

// EncodePoll reads one task.
func EncodePoll(id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodGet, Path: TasksPath + "?task_ids=" + url.QueryEscape(id)}
}

// DecodePoll reads the task id of a poll that names one task.
func DecodePoll(w *wire.Inbound) (string, bool) {
	p, q, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	if p != TasksPath || w.Method != http.MethodGet {
		return "", false
	}
	v, err := url.ParseQuery(q)
	id := v.Get("task_ids")
	if err != nil || id == "" || strings.Contains(id, ",") || len(v) != 1 {
		return "", false
	}
	return id, true
}

// EncodeList lists tasks of one product type (video, image): limit and cursor from the page, the state
// as a status filter; start_time, end_time and other filters from the query's Extra.
func EncodeList(q *neutral.JobQuery, name, product string) *wire.Outbound {
	var b wirejson.Builder
	x := q.Extra.Of(name)
	for _, k := range []string{"start_time", "end_time"} {
		if v, ok := x[k]; ok {
			b.Set(k, v)
		}
	}
	if p := q.Page; p != nil && p.After != "" {
		b.Set("cursor", p.After)
	}
	if p := q.Page; p != nil && p.Limit != nil {
		b.Set("limit", *p.Limit)
	}
	var filters []json.RawMessage
	if q.Status != "" {
		filters = append(filters, mediawire.JSON(map[string]any{"key": "status", "values": []string{WireStatus(&neutral.Job{Status: q.Status}, false, "succeeded")}}))
	}
	if raw, ok := x["filters"]; ok {
		var more []json.RawMessage
		_ = json.Unmarshal(raw, &more)
		filters = append(filters, more...)
	} else {
		filters = append(filters, mediawire.JSON(map[string]any{"key": "product_type", "values": []string{product}}))
	}
	b.Set("filters", filters)
	extra := mediawire.Wire(q.Extra, name)
	for _, k := range mediawire.SortedKeys(extra) {
		if k != "start_time" && k != "end_time" && k != "filters" {
			b.Set(k, extra[k])
		}
	}
	return JSONRequest(http.MethodPost, TasksPath, b.Bytes())
}

// DecodeList reads a list request; filters other than one status and the codec's own product type stay
// in Extra.
func DecodeList(w *wire.Inbound, name, product string) (*neutral.JobQuery, bool) {
	if strings.TrimPrefix(w.Path, "/") != TasksPath || w.Method != http.MethodPost {
		return nil, false
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, false
	}
	q := &neutral.JobQuery{}
	if raw, ok := o["cursor"]; ok {
		var c string
		if json.Unmarshal(raw, &c) == nil && c != "" {
			delete(o, "cursor")
			q.Page = &neutral.Page{After: c}
		}
	}
	var limit int
	if ok, _ := o.Take("limit", &limit); ok {
		if q.Page == nil {
			q.Page = &neutral.Page{}
		}
		q.Page.Limit = &limit
	}
	var filters []struct {
		Key    string   `json:"key"`
		Values []string `json:"values"`
	}
	raw, _ := o.TakeRaw("filters")
	_ = json.Unmarshal(raw, &filters)
	var rest []json.RawMessage
	ownProduct := false
	for _, f := range filters {
		switch {
		case f.Key == "status" && len(f.Values) == 1 && Statuses[f.Values[0]] != "" && q.Status == "":
			q.Status = Statuses[f.Values[0]]
		case f.Key == "product_type" && len(f.Values) == 1 && f.Values[0] == product && !ownProduct:
			ownProduct = true
		default:
			rest = append(rest, mediawire.JSON(f))
		}
	}
	if !ownProduct {
		if rest == nil {
			rest = []json.RawMessage{}
		}
	}
	if rest != nil {
		q.Extra.Set(name, "filters", mediawire.JSON(rest))
	}
	mediawire.Keep(&q.Extra, name, o.Rest())
	return q, true
}

// Task is one task object of a create, poll or list answer, read by Kling's field names.
type Task struct {
	Job neutral.Job
	// Outputs of the kind the codec reads (video, image); Others is the outputs list as it came with those
	// outputs null (audio, voice, element outputs in their places), nil where every output is the codec's.
	Outputs []wirejson.Object
	Others  []json.RawMessage
	// Usage of a finished Kling 4.0 task: output_duration and input_duration, in seconds.
	Usage *neutral.Usage
	Rest  map[string]json.RawMessage
}

// ReadTask reads a task object; outputs of type kind are the codec's.
func ReadTask(raw json.RawMessage, name, kind string) (*Task, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s task: %w", name, err)
	}
	t := &Task{}
	t.Job.ID = o.String("id")
	if st := o.String("status"); st != "" {
		t.Job.Status, t.Job.Detail = Statuses[st], st
	}
	if raw, ok := o.TakeRaw("message"); ok {
		var msg string
		_ = json.Unmarshal(raw, &msg)
		if t.Job.Status == neutral.JobFailed {
			t.Job.Error = &neutral.Error{Kind: neutral.ErrOther, Message: msg, Origin: name}
		} else {
			o["message"] = raw
		}
	}
	var outs []json.RawMessage
	if _, err := o.Take("outputs", &outs); err != nil {
		return nil, err
	}
	foreign := false
	for _, x := range outs {
		oo, err := wirejson.Parse(x)
		if err != nil {
			return nil, err
		}
		var typ string
		_ = json.Unmarshal(oo["type"], &typ)
		if typ == kind {
			delete(oo, "type")
			t.Outputs = append(t.Outputs, oo)
			t.Others = append(t.Others, json.RawMessage("null"))
		} else {
			foreign = true
			t.Others = append(t.Others, x)
		}
	}
	if !foreign && len(outs) > 0 {
		t.Others = nil
	}
	if outs != nil && len(outs) == 0 {
		t.Others = []json.RawMessage{}
	}
	if raw, ok := o.TakeRaw("usage"); ok {
		if t.Usage, err = ReadUsage(raw, name); err != nil {
			return nil, err
		}
		t.Usage.Raw = raw
	}
	t.Rest = o.Rest()
	return t, nil
}

// ReadUsage reads a task's usage object: output_duration and input_duration as video_out_seconds and
// video_in_seconds (exact, their literals also kept), the other members in the usage's Extra. A
// duration that is no number of seconds of 0 or more is left out of Units and named in Unread (its
// literal kept all the same); only an object that cannot be read at all is an error.
func ReadUsage(raw []byte, name string) (*neutral.Usage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{Units: map[string]neutral.Decimal{}}
	for _, f := range [...][2]string{{"output_duration", "video_out_seconds"}, {"input_duration", "video_in_seconds"}} {
		field, meter := f[0], f[1]
		if r, ok := o.TakeRaw(field); ok && !jsonscan.IsNull(r) {
			// a length that is no number of seconds (0 or more) is left out of Units, named in Unread
			if v, _, err := Decimal(r); err == nil && v.Sign() >= 0 {
				u.Units[meter] = v
			} else {
				u.AddUnread(field, r, neutral.CountIn(neutral.UsageUnits, meter))
			}
			u.Extra.Set(name, field, r)
		}
	}
	mediawire.Keep(&u.Extra, name, o.Rest())
	return u, nil
}

// WriteTask writes a task object; outputs are the codec's, each given its type, in the places others
// leaves for them (null), else after them.
func WriteTask(j *neutral.Job, own bool, outputs []json.RawMessage, others []json.RawMessage, usage *neutral.Usage, name string, rest map[string]json.RawMessage) json.RawMessage {
	var b wirejson.Builder
	b.Set("id", j.ID)
	b.Set("status", WireStatus(j, own, "succeeded"))
	if j.Error != nil {
		b.Set("message", j.Error.Message)
	}
	if outputs != nil || others != nil {
		all := []json.RawMessage{}
		next := 0
		for _, o := range others {
			if string(o) == "null" {
				if next < len(outputs) {
					all = append(all, outputs[next])
					next++
				}
				continue
			}
			all = append(all, o)
		}
		b.Set("outputs", append(all, outputs[next:]...))
	}
	if usage != nil {
		var ub wirejson.Builder
		x := usage.Extra.Of(name)
		for _, f := range [...][2]string{{"input_duration", "video_in_seconds"}, {"output_duration", "video_out_seconds"}} {
			field, meter := f[0], f[1]
			v, ok := usage.Units[meter]
			if !ok {
				// not read: in this dialect's answer (its member kept), the value as it came, never one kept
				// from before (neutral.Usage.UnreadValue); in another's, left out
				if _, own := x[field]; !own {
					continue
				}
				if raw, unread := usage.UnreadValue(neutral.CountIn(neutral.UsageUnits, meter)); unread {
					ub.Set(field, raw)
				}
				continue
			}
			if raw, ok := x[field]; ok {
				if d, _, err := Decimal(raw); err == nil && d.Cmp(v) == 0 {
					ub.Set(field, raw)
					continue
				}
			}
			ub.Set(field, string(v))
		}
		ux := mediawire.Wire(usage.Extra, name)
		for _, k := range mediawire.SortedKeys(ux) {
			if k != "input_duration" && k != "output_duration" {
				ub.Set(k, ux[k])
			}
		}
		b.Set("usage", json.RawMessage(ub.Bytes()))
	}
	for _, k := range mediawire.SortedKeys(rest) {
		b.Set(k, rest[k])
	}
	return b.Bytes()
}

// HasUsage reports whether a task's usage object has something to say of u: a length in Units, or one
// it stated that could not be read (written back as it came).
func HasUsage(u *neutral.Usage) bool {
	return u != nil && (len(u.Units) > 0 || u.Unstated(neutral.CountIn(neutral.UsageUnits, "video_out_seconds")) ||
		u.Unstated(neutral.CountIn(neutral.UsageUnits, "video_in_seconds")))
}

// TaskData reads the data of a tasks-API answer: one task (create) or a list of tasks (poll); list says
// which.
func TaskData(data json.RawMessage) (task json.RawMessage, list bool, err error) {
	s := strings.TrimSpace(string(data))
	if strings.HasPrefix(s, "[") {
		var l []json.RawMessage
		if err := json.Unmarshal(data, &l); err != nil {
			return nil, true, err
		}
		if len(l) != 1 {
			return nil, true, fmt.Errorf("a poll answer with %d tasks", len(l))
		}
		return l[0], true, nil
	}
	return data, false, nil
}

// ReadPage reads a tasks list answer's data ({"result", "count", "next_cursor", "has_more"}): each task
// by read.
func ReadPage(data json.RawMessage, name string, read func(json.RawMessage) (neutral.ListedJob, error)) (*neutral.JobPage, error) {
	o, err := wirejson.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s list: %w", name, err)
	}
	p := &neutral.JobPage{Origin: name, Jobs: []neutral.ListedJob{}}
	var items []json.RawMessage
	if _, err := o.Take("result", &items); err != nil {
		return nil, err
	}
	for _, it := range items {
		j, err := read(it)
		if err != nil {
			return nil, err
		}
		p.Jobs = append(p.Jobs, j)
	}
	p.Next = o.String("next_cursor")
	if _, err := o.Take("has_more", &p.HasMore); err != nil {
		return nil, err
	}
	mediawire.Keep(&p.Extra, name, o.Rest())
	return p, nil
}

// WritePage writes a tasks list answer's data.
func WritePage(p *neutral.JobPage, name string, items []json.RawMessage) json.RawMessage {
	var b wirejson.Builder
	if items == nil {
		items = []json.RawMessage{}
	}
	b.Set("result", items)
	x := mediawire.Wire(p.Extra, name)
	if c, ok := x["count"]; ok {
		b.Set("count", c)
	}
	b.Set("next_cursor", p.Next)
	b.Set("has_more", p.HasMore)
	for _, k := range mediawire.SortedKeys(x) {
		if k != "count" {
			b.Set(k, x[k])
		}
	}
	return b.Bytes()
}

// ListedTask reads a listed task: its state and the times create_time and update_time (milliseconds);
// its outputs, usage and billing stay in Extra (a poll reads them).
func ListedTask(raw json.RawMessage, name string) (neutral.ListedJob, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.ListedJob{}, fmt.Errorf("%s task: %w", name, err)
	}
	var j neutral.ListedJob
	j.ID = o.String("id")
	if st := o.String("status"); st != "" {
		j.Status, j.Detail = Statuses[st], st
	}
	if j.Status == neutral.JobFailed {
		if raw, ok := o.TakeRaw("message"); ok {
			var msg string
			_ = json.Unmarshal(raw, &msg)
			j.Error = &neutral.Error{Kind: neutral.ErrOther, Message: msg, Origin: name}
		}
	}
	for field, dst := range map[string]*int64{"create_time": &j.Created, "update_time": &j.Updated} {
		if _, err := o.Take(field, dst); err != nil {
			return j, fmt.Errorf("%s: %w", field, err)
		}
	}
	mediawire.Keep(&j.Extra, name, o.Rest())
	return j, nil
}

// WriteListed writes a listed task.
func WriteListed(j neutral.ListedJob, name string) json.RawMessage {
	rest := map[string]json.RawMessage{}
	for k, v := range mediawire.Wire(j.Extra, name) {
		rest[k] = v
	}
	if j.Created != 0 {
		rest["create_time"] = mediawire.JSON(j.Created)
	}
	if j.Updated != 0 {
		rest["update_time"] = mediawire.JSON(j.Updated)
	}
	return WriteTask(&j.Job, Statuses[j.Detail] == j.Status, nil, nil, nil, name, rest)
}

// Content is one member of a contents list: its type, and a text, url, element_id or voice_id, with the
// reference id (id) the prompt names it by.
type Content struct {
	Type string
	Raw  wirejson.Object
}

// ReadContents reads a contents list.
func ReadContents(raw json.RawMessage) ([]Content, error) {
	var l []json.RawMessage
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, err
	}
	var out []Content
	for _, x := range l {
		o, err := wirejson.Parse(x)
		if err != nil {
			return nil, err
		}
		out = append(out, Content{Type: o.String("type"), Raw: o})
	}
	return out, nil
}

// Input turns a contents member into a media input: url as media (a data URL or plain base64 as data),
// id as Name, element_id as an input of no stated role (only Kling knows an element), voice_id as Voice;
// the rest of the member stays in the input's Extra, with its type where the role does not say it.
func Input(c Content, role neutral.MediaRole, kind, name, ownType string) neutral.MediaInput {
	o := c.Raw
	in := neutral.MediaInput{Role: role, Kind: kind, Name: o.String("id")}
	switch {
	case o["element_id"] != nil:
		var id json.Number
		raw, _ := o.TakeRaw("element_id")
		if json.Unmarshal(raw, &id) == nil {
			in.Media = neutral.Media{FileID: id.String()}
			if raw[0] != '"' {
				mediawire.SetMark(&in.Extra, name, "element_id", "number")
			}
		}
	case o["voice_id"] != nil:
		in.Voice = &neutral.VoiceRef{ID: o.String("voice_id"), Origin: name}
	default:
		in.Media = ParseMedia(o.String("url"))
	}
	if c.Type != ownType {
		mediawire.SetMark(&in.Extra, name, "type", c.Type)
	}
	mediawire.Keep(&in.Extra, name, o.Rest())
	return in
}

// Member writes a media input as a contents member of type typ.
func Member(in neutral.MediaInput, typ, name string) json.RawMessage {
	var b wirejson.Builder
	b.Set("type", typ)
	switch {
	case typ == "element":
		if mediawire.Mark(in.Extra, name, "element_id") == "number" {
			b.Set("element_id", json.RawMessage(in.Media.FileID))
		} else {
			b.Set("element_id", in.Media.FileID)
		}
	case typ == "voice":
		b.Set("voice_id", in.Voice.ID)
	default:
		b.Set("url", MediaString(in.Media))
	}
	if in.Name != "" {
		b.Set("id", in.Name)
	}
	b.Merge(mediawire.Wire(in.Extra, name))
	return b.Bytes()
}

// CheckMember reports the fields of input i a contents member of type typ does not carry: an element
// carries its id (the file id), a voice its voice id, other members the media's URL or bytes; each its
// name (the id the prompt cites it by).
func CheckMember(d *wire.Diagnosis, i int, in *neutral.MediaInput, typ string) {
	at := func() string { return wire.InputPath(i) }
	switch typ {
	case "element":
		wire.UnsentMedia(d, at, "a Kling element", &in.Media, "file_id")
	case "voice":
		wire.UnsentMedia(d, at, "a Kling voice", &in.Media)
	default:
		wire.UnsentMedia(d, at, "a Kling media member", &in.Media, "data", "url", "mime_type")
	}
}

// InlineTypes notes inline media whose MIME type is not sent: Kling takes Base64 without a data: prefix,
// and reads the type from the bytes.
func InlineTypes(d *wire.Diagnosis, in []neutral.MediaInput) {
	for i, x := range in {
		if x.Media.URL == "" && x.Media.Data != nil && x.Media.MIMEType != "" {
			d.Note("media_type_from_bytes", wire.InputPath(i)+".media.mime_type", "Kling takes Base64 without a MIME type and reads the type from the bytes; it is not sent")
		}
	}
}

// ParseMedia reads a media field that takes a URL or Base64 data (without a data: prefix).
func ParseMedia(s string) neutral.Media {
	if s == "" {
		return neutral.Media{}
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "data:") {
		return dataurl.Parse(s)
	}
	m := dataurl.Parse("data:;base64," + s)
	if m.Data == nil {
		return neutral.Media{URL: s}
	}
	return m
}

// MediaString writes a media field: a URL, or inline data as Base64 without a data: prefix.
func MediaString(m neutral.Media) string {
	if m.URL != "" {
		return m.URL
	}
	u := dataurl.Of(m)
	if _, data, ok := strings.Cut(u, ";base64,"); ok {
		return data
	}
	return u
}
