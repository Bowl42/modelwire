package dsasr

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Vocabulary reads instant hot words, {"word": weight, ...}, in the order written.
func Vocabulary(name string, raw []byte) ([]neutral.Keyword, error) {
	var out []neutral.Keyword
	var inner error
	_, err := jsonscan.Each(raw, 0, func(m jsonscan.Member) bool {
		n, ok := jsonscan.Int(raw[m.Start:m.End])
		if !ok {
			inner = fmt.Errorf("%s: vocabulary: the weight of %q is not an integer", name, m.Name())
			return false
		}
		out = append(out, neutral.Keyword{Text: m.Name(), Weight: &n})
		return true
	})
	if inner != nil {
		return nil, inner
	}
	if err != nil {
		return nil, fmt.Errorf("%s: vocabulary: %w", name, err)
	}
	return out, nil
}

// AppendVocabulary appends keywords as the vocabulary object (each must have its weight).
func AppendVocabulary(b []byte, ks []neutral.Keyword) []byte {
	b = append(b, '{')
	for i, k := range ks {
		if i > 0 {
			b = append(b, ',')
		}
		t, _ := json.Marshal(k.Text)
		b = append(append(b, t...), ':')
		w := 0
		if k.Weight != nil {
			w = *k.Weight
		}
		b = strconv.AppendInt(b, int64(w), 10)
	}
	return append(b, '}')
}

// CheckVocabulary reports keywords the vocabulary object cannot carry: one without a weight (the object
// maps each word to its weight), and a word given twice (an object names a member once).
func CheckVocabulary(d *wire.Diagnosis, ks []neutral.Keyword) {
	for i, k := range ks {
		p := "keywords[" + strconv.Itoa(i) + "]"
		if k.Weight == nil {
			d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: p + ".weight",
				Message: "vocabulary maps each hot word to an integer weight"})
		}
		for _, j := range ks[:i] {
			if j.Text == k.Text {
				d.Add(wire.Unrep("field_unrepresentable", p, wire.ImpactChangesGenerationControl, "vocabulary names the hot word %q once", k.Text))
				break
			}
		}
	}
}

// Unrep reports a request field the dialect has no place for.
func Unrep(d *wire.Diagnosis, name, path string, impact wire.Impact, what string) {
	d.Add(wire.Unrep("field_unrepresentable", path, impact, "%s has no field for %s", name, what))
}

// CheckCommon reports what no DashScope transcription dialect carries: a translation (they transcribe),
// a target language, a temperature, a prompt, known speakers, an end-user id, a response format, the
// audio's file name and descriptions (UnsentAudio), and the fields of other dialects' Extra.
func CheckCommon(d *wire.Diagnosis, name string, r *neutral.TranscriptionRequest) {
	wire.ForeignExtra(d, "", r.Extra, name)
	UnsentAudio(d, name, &r.Audio)
	if r.Task == neutral.TaskTranslate {
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "task",
			Message: name + " transcribes; it does not translate"})
	}
	if r.Target != "" {
		Unrep(d, name, "target", wire.ImpactRemovesSetting, "a target language")
	}
	if r.Temperature != nil {
		Unrep(d, name, "temperature", wire.ImpactRemovesSetting, "a temperature")
	}
	if r.Prompt != "" {
		Unrep(d, name, "prompt", wire.ImpactChangesGenerationControl, "a prompt")
	}
	if r.Speakers != nil && len(r.Speakers.Known) > 0 {
		Unrep(d, name, "speakers.known", wire.ImpactRemovesInput, "known speakers")
	}
	if r.Format != "" {
		Unrep(d, name, "format", wire.ImpactChangesOutputFormat, "a response format")
	}
	if r.User != "" {
		Unrep(d, name, "user", wire.ImpactRemovesMetadata, "an end-user id")
	}
}

// CheckAudioURL reports audio a dialect that takes it by URL only cannot carry.
func CheckAudioURL(d *wire.Diagnosis, name string, m *neutral.Media) {
	switch {
	case m.URL == "" && m.Data == nil && m.FileID == "":
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "audio", Message: "the audio's URL is required"})
	case m.URL == "":
		d.Add(wire.Issue{Code: "media_source_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "audio",
			Message: name + " takes the audio by URL only"})
	}
}

// NoDiarization states the rule of a dialect with no diarization field, whose model never labels
// speakers: Diarize true is unrepresentable; Diarize false is what the model does anyway, noted.
func NoDiarization(d *wire.Diagnosis, name string, r *neutral.TranscriptionRequest) {
	switch {
	case r.Diarize == nil:
	case *r.Diarize:
		Unrep(d, name, "diarize", wire.ImpactRemovesSetting, "speaker diarization")
	default:
		wire.AsAsked(d, "diarize", name+" never labels speakers")
	}
}

// UnsentAudio reports the fields of the audio no DashScope transcription dialect has a place for (each
// takes the audio as a URL, or inline as a data: URL with its media type): a file name, a title, a
// context, a detail level, citations. It allocates nothing for audio with none of them.
func UnsentAudio(d *wire.Diagnosis, name string, m *neutral.Media) {
	for _, f := range [...]struct {
		set         bool
		field, word string
	}{{m.Filename != "", "filename", "a file name"}, {m.Title != "", "title", "a title"}, {m.Context != "", "context", "a context"},
		{m.Detail != "", "detail", "a detail level"}, {m.Citations, "citations", "citations"}} {
		if f.set {
			d.Add(wire.Unrep("media_field_unrepresentable", "audio."+f.field, wire.ImpactRemovesMetadata,
				"%s carries %s of the audio nowhere", name, f.word))
		}
	}
}
