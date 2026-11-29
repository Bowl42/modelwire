// Package dsvideo holds what DashScope's asynchronous video codecs share (video synthesis,
// image-to-video): the answer to a task's start and to each poll, {"request_id",
// "output": {"task_id", "task_status", "submit_time", ..., "video_url", "code", "message"}, "usage"},
// and the video usage fields.
package dsvideo

import (
	"fmt"
	"strconv"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Hooks read and write what a codec's tasks add to the common answer.
type Hooks struct {
	// Output reads the output's fields the codec models (outputs other than video_url) into the job.
	Output func(out wirejson.Object, j *neutral.VideoJob) error
	// WriteOutput writes them back.
	WriteOutput func(out *wirejson.Builder, j *neutral.VideoJob)
}

// Decode reads a task's start or a poll's answer: the task id and status, the error of a failed task,
// the video, the usage; the rest stays in Extra.
func Decode(name string, body []byte, h Hooks) (*neutral.VideoJob, error) {
	resp, err := dsapi.ParseResponse(name, body)
	if err != nil {
		return nil, err
	}
	if resp.Output == nil {
		return nil, fmt.Errorf("%s response: no output", name)
	}
	j := &neutral.VideoJob{Origin: name}
	out := resp.Output
	j.ID = out.String("task_id")
	st := out.String("task_status")
	j.Status, j.Detail = dsapi.Statuses[st], st
	j.Error = dsapi.JobError(name, out.String("code"), out.String("message"))
	if u := out.String("video_url"); u != "" {
		j.Videos = []neutral.Video{{Media: neutral.Media{URL: u}}}
	}
	if h.Output != nil {
		if err := h.Output(out, j); err != nil {
			return nil, fmt.Errorf("%s response: %w", name, err)
		}
	}
	if resp.Usage != nil {
		j.Usage = VideoUsage(name, resp.Usage)
		j.Usage.Raw = resp.UsageRaw
		resp.Usage = nil
		if s, ok := j.Usage.Units["video_out_seconds"]; ok && len(j.Videos) == 1 {
			secs, _ := s.Rat().Float64()
			j.Videos[0].Seconds = &secs
		}
	}
	resp.Keep(&j.Extra, name)
	return j, nil
}

// Encode writes a job as the answer to a start or a poll.
func Encode(name string, j *neutral.VideoJob, h Hooks) []byte {
	var b dsapi.ResponseBuilder
	b.Output.Set("task_id", j.ID)
	st := j.Detail
	if st == "" || j.Origin != name {
		st = dsapi.WireStatuses[j.Status]
	}
	if st != "" {
		b.Output.Set("task_status", st)
	}
	for _, v := range j.Videos[:min(1, len(j.Videos))] {
		b.Output.Set("video_url", v.Media.URL)
	}
	if h.WriteOutput != nil {
		h.WriteOutput(&b.Output, j)
	}
	if j.Error != nil {
		code := j.Error.Code
		if code == "" || j.Error.Origin != name {
			code = "InternalError"
		}
		b.Output.Set("code", code)
		b.Output.Set("message", j.Error.Message)
	}
	if j.Usage != nil {
		WriteVideoUsage(name, &b.Usage, j.Usage)
	}
	return b.Bytes(j.Extra, name)
}

var unitFields = []struct{ field, meter string }{
	{"output_video_duration", "video_out_seconds"}, {"video_duration", "video_out_seconds"},
	{"input_video_duration", "video_in_seconds"}, {"video_count", "videos_out"},
}

// DecodeVideoUsage reads a usage object on its own as Decode reads a task's (VideoUsage).
func DecodeVideoUsage(name string, raw []byte) (*neutral.Usage, error) {
	o, err := dsapi.ParseUsage(name, raw)
	if err != nil {
		return nil, err
	}
	return VideoUsage(name, o), nil
}

// VideoUsage reads a video task's usage: output_video_duration (video_duration on older models) counts
// as video_out_seconds, input_video_duration as video_in_seconds, video_count as videos_out; the other
// fields (duration, the billed total; SR, ratio, size, fps) stay in the usage's Extra. An amount that is
// not one (a string, a negative number) is left out and named in Unread, kept as it came (never read from
// the older field instead), the others read. The durations are read exactly as written (videoretalk's
// video_duration is a float, https://help.aliyun.com/zh/model-studio/videoretalk-api); video_count is
// an integer (https://help.aliyun.com/zh/model-studio/text-to-video-api-reference): a fraction is unread.
func VideoUsage(name string, o wirejson.Object) *neutral.Usage {
	u := &neutral.Usage{Units: map[string]neutral.Decimal{}}
	// output_video_duration came (read or not): video_duration is not read in its place
	outCame := !jsonscan.IsNull(o["output_video_duration"])
	for _, f := range unitFields {
		c := neutral.CountIn(neutral.UsageUnits, f.meter)
		switch {
		case f.field == "video_duration" && outCame:
		case f.field == "video_count":
			var n int
			if dsapi.ReadCount(u, o, f.field, &n, c) {
				u.Units[f.meter] = neutral.Decimal(strconv.Itoa(n))
			}
		default:
			if v, ok := dsapi.ReadDecimal(u, o, f.field, c); ok {
				u.Units[f.meter] = v
				if f.field == "video_duration" {
					mediawire.SetMark(&u.Extra, name, "out_field", f.field)
				}
			}
		}
	}
	mediawire.Keep(&u.Extra, name, o.Rest())
	return u
}

// WriteVideoUsage writes a usage VideoUsage read; video_out_seconds of another dialect's usage goes in
// output_video_duration.
func WriteVideoUsage(name string, b *wirejson.Builder, u *neutral.Usage) {
	// the API reference marks no usage member required (its response tables label none required or
	// optional; checked 2026-11-22, https://help.aliyun.com/zh/model-studio/text-to-video-api-reference): a
	// member the usage does not state is left out, no loss raised
	out := "output_video_duration"
	if f := mediawire.Mark(u.Extra, name, "out_field"); f != "" {
		out = f
	}
	for _, f := range []struct{ field, meter string }{{out, "video_out_seconds"},
		{"input_video_duration", "video_in_seconds"}, {"video_count", "videos_out"}} {
		if v, ok := u.Units[f.meter]; ok {
			b.Set(f.field, v)
		}
	}
	b.Merge(u.Extra.Of(name))
}
