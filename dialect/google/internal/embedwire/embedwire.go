// Package embedwire holds the wire pieces of the Gemini API's embedding methods that the codecs of
// google.embed_content (embedContent, batchEmbedContents) and google.async_batch_embed_content
// (asyncBatchEmbedContent) share: the EmbedContentRequest object (model, content, embedContentConfig),
// read strictly and written with its media as lazy base64 body segments; the taskType words; the
// EmbedContentResponse object (embedding, usageMetadata) read one record at a time; and the
// EmbeddingUsageMetadata object.
//
// Sources (read 2026-11-20): https://aistudio.google.com/api-reference/embeddings/embed-content.md,
// https://aistudio.google.com/api-reference/embeddings/batch-embed-contents.md,
// https://aistudio.google.com/api-reference/batch-api/async-batch-embed-content.md and
// https://aistudio.google.com/docs/embeddings.md.
package embedwire

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/dialect/google/internal/gc"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// APIVersion is the API version the encoders put in paths.
const APIVersion = "v1beta"

// ---------------------------------------------------------------- task types

// Purposes are the reference's TaskType values, each with the registry embedding_purposes word it is
// (TASK_TYPE_UNSPECIFIED, "Unset value, which will default to one of the other enum values", is no
// purpose).
var Purposes = [...][2]string{
	{"query", "RETRIEVAL_QUERY"},
	{"document", "RETRIEVAL_DOCUMENT"},
	{"similarity", "SEMANTIC_SIMILARITY"},
	{"classification", "CLASSIFICATION"},
	{"clustering", "CLUSTERING"},
	{"question_answering", "QUESTION_ANSWERING"},
	{"fact_verification", "FACT_VERIFICATION"},
	{"code_query", "CODE_RETRIEVAL_QUERY"},
}

// TaskType is the dialect's taskType value of a purpose word; "" where it defines none.
func TaskType(word string) string {
	for _, p := range Purposes {
		if p[0] == word {
			return p[1]
		}
	}
	return ""
}

// PurposeWord is the purpose word of a taskType value; "" where it is none of the table's.
func PurposeWord(taskType string) string {
	for _, p := range Purposes {
		if p[1] == taskType {
			return p[0]
		}
	}
	return ""
}

// ---------------------------------------------------------------- the request object

// Config is the embedContentConfig of one EmbedContentRequest: the members the neutral form models, and
// the others as they came (Kept: documentOcr, audioTrackExtraction, members the reference does not
// list).
type Config struct {
	Title                string
	TaskType             string
	AutoTruncate         *bool
	OutputDimensionality *int
	Kept                 map[string]json.RawMessage
	// Top names the members (taskType, outputDimensionality) written at the request's top level, as the
	// embeddings guide's REST samples place them, rather than in embedContentConfig.
	Top []string
}

// TopMark is the private marker ("@" + TopMark in an input's Extra) listing the config members its
// request carried at its top level.
const TopMark = "top"

// topMembers are the config members the guide's samples write at the request's top level.
var topMembers = [...]string{"taskType", "outputDimensionality"}

func (c *Config) empty() bool {
	return c.Title == "" && (c.TaskType == "" || contains(c.Top, "taskType")) && c.AutoTruncate == nil &&
		(c.OutputDimensionality == nil || contains(c.Top, "outputDimensionality")) && len(c.Kept) == 0
}

// ModelName is a model's resource name: models/{model}, or the model as it is where it names its own
// collection (tunedModels/x).
func ModelName(model string) string {
	if strings.Contains(model, "/") {
		return model
	}
	return "models/" + model
}

// ModelID is the model of a resource name (models/x: x).
func ModelID(name string) string { return strings.TrimPrefix(name, "models/") }

// WriteRequest writes an EmbedContentRequest: model (where model is not empty), content (the input's
// parts, then the members of its Extra "content" object), embedContentConfig, then the members of kept
// (the request's members the neutral form does not model). origin is the dialect whose Extra the parts
// keep their own members in.
func WriteRequest(w *gc.Writer, origin, model string, in *neutral.EmbeddingInput, cfg *Config, kept map[string]json.RawMessage) error {
	w.S("{")
	if model != "" {
		w.Key("model")
		w.Str(ModelName(model))
	}
	w.Key("content")
	w.S(`{"parts":[`)
	for j := range in.Parts {
		if j > 0 {
			w.S(",")
		}
		if err := writePart(w, origin, &in.Parts[j]); err != nil {
			return fmt.Errorf("parts[%d]: %w", j, err)
		}
	}
	w.S("]")
	if raw, ok := in.Extra.Of(origin)["content"]; ok {
		m, err := members(raw)
		if err != nil {
			return fmt.Errorf("extra content: %w", err)
		}
		w.Merge(m, "parts")
	}
	w.S("}")
	var top []string
	if cfg.TaskType != "" && contains(cfg.Top, "taskType") {
		w.Key("taskType")
		w.Str(cfg.TaskType)
		top = append(top, "taskType")
	}
	if cfg.OutputDimensionality != nil && contains(cfg.Top, "outputDimensionality") {
		w.Key("outputDimensionality")
		w.Int(*cfg.OutputDimensionality)
		top = append(top, "outputDimensionality")
	}
	if !cfg.empty() {
		w.Key("embedContentConfig")
		w.S("{")
		var built []string
		if cfg.Title != "" {
			w.Key("title")
			w.Str(cfg.Title)
			built = append(built, "title")
		}
		if cfg.TaskType != "" && !contains(top, "taskType") {
			w.Key("taskType")
			w.Str(cfg.TaskType)
			built = append(built, "taskType")
		}
		if cfg.AutoTruncate != nil {
			w.Key("autoTruncate")
			w.S(strconv.FormatBool(*cfg.AutoTruncate))
			built = append(built, "autoTruncate")
		}
		if cfg.OutputDimensionality != nil && !contains(top, "outputDimensionality") {
			w.Key("outputDimensionality")
			w.Int(*cfg.OutputDimensionality)
			built = append(built, "outputDimensionality")
		}
		w.Merge(cfg.Kept, built...)
		w.S("}")
	}
	w.Merge(kept, append(top, "model", "content", "embedContentConfig")...)
	w.S("}")
	return nil
}

// members reads a kept JSON object's members.
func members(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

const mediaPrefix = "MEDIA_RESOLUTION_"

// writePart writes a Part: text, inlineData (bytes, as a lazy base64 segment), fileData (a URL or a Files
// API file), or an opaque part of origin's as it came; then the part's kept members.
func writePart(w *gc.Writer, origin string, p *neutral.Part) error {
	if p.Type == neutral.PartOpaque {
		if p.Origin != origin || len(p.Raw) == 0 {
			return fmt.Errorf("an opaque part of %s has no place", p.Origin)
		}
		w.B(p.Raw)
		return nil
	}
	ex := p.Extra.Of(origin)
	w.S("{")
	var built []string
	switch p.Type {
	case neutral.PartText:
		w.Key("text")
		w.Str(p.Text)
		built = append(built, "text")
	default:
		m := p.Media
		if m == nil {
			return fmt.Errorf("a %s part without media", p.Type)
		}
		key := "fileData"
		if m.Data != nil {
			key = "inlineData"
		}
		w.Key(key)
		built = append(built, key)
		w.S("{")
		var mb []string
		switch {
		case m.Data != nil:
			if m.MIMEType == "" {
				return fmt.Errorf("inline %s without a MIME type", p.Type)
			}
			w.Key("mimeType")
			w.Str(m.MIMEType)
			w.Key("data")
			w.S(`"`)
			w.Base64(m.Data)
			w.S(`"`)
			mb = append(mb, "mimeType", "data")
		case m.URL != "" || m.FileID != "":
			if m.MIMEType != "" {
				w.Key("mimeType")
				w.Str(m.MIMEType)
				mb = append(mb, "mimeType")
			}
			u := m.URL
			if u == "" {
				u = m.FileID
			}
			w.Key("fileUri")
			w.Str(u)
			mb = append(mb, "fileUri")
		default:
			return fmt.Errorf("a %s part without data, URL or file", p.Type)
		}
		if m.Filename != "" {
			w.Key("displayName")
			w.Str(m.Filename)
			mb = append(mb, "displayName")
		}
		if raw, ok := ex[key]; ok {
			km, err := members(raw)
			if err != nil {
				return fmt.Errorf("extra %s: %w", key, err)
			}
			w.Merge(km, mb...)
		}
		w.S("}")
		if lv, ok := mediaLevel(m.Detail); ok {
			w.Key("mediaResolution")
			w.S(`{"level":`)
			w.Str(lv)
			w.S("}")
			built = append(built, "mediaResolution")
		}
	}
	w.Merge(ex, append(built, "inlineData", "fileData")...)
	w.S("}")
	return nil
}

// mediaLevel is the mediaResolution level of a detail word.
func mediaLevel(detail string) (string, bool) {
	switch detail {
	case "low", "medium", "high", "ultra_high":
		return mediaPrefix + strings.ToUpper(detail), true
	}
	return "", false
}

// Writable reports why a part cannot be written ("" where it can).
func Writable(origin string, p *neutral.Part) string {
	switch p.Type {
	case neutral.PartText:
		return ""
	case neutral.PartImage, neutral.PartAudio, neutral.PartVideo, neutral.PartDocument, neutral.PartFile:
		m := p.Media
		switch {
		case m == nil:
			return "a media part without media"
		case m.Data != nil && m.MIMEType == "":
			return "inline media need their MIME type"
		case m.Data == nil && m.URL == "" && m.FileID == "":
			return "a media part without data, URL or file"
		case m.Data == nil && m.URL == "" && wire.ForeignFile(*p, origin):
			return "a file stored by another API has no place"
		}
		return ""
	case neutral.PartOpaque:
		if p.Origin == origin && len(p.Raw) > 0 {
			return ""
		}
	}
	return "an embedding input takes text, images, audio, video and documents"
}

// ---------------------------------------------------------------- reading the request object

// Request is one EmbedContentRequest as read.
type Request struct {
	// Model is the model the request names (models/ stripped); "" where it names none.
	Model string
	Input neutral.EmbeddingInput
	// Config is its embedContentConfig, Title also set on Input.
	Config Config
	// HasConfig: the request has an embedContentConfig member.
	HasConfig bool
	// Rest are the request's members the codec does not read.
	Rest map[string]json.RawMessage
}

// ReadRequest reads an EmbedContentRequest strictly; the members of its content and parts the neutral form
// does not model go in the input's and parts' Extra under origin.
func ReadRequest(raw json.RawMessage, origin, where string) (*Request, error) {
	o, err := gc.Parse(raw, where)
	if err != nil {
		return nil, err
	}
	r := &Request{}
	if s, ok, err := o.String("model"); err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	} else if ok {
		r.Model = ModelID(s)
	}
	craw, ok := o.Take("content")
	if !ok {
		return nil, fmt.Errorf("%s has no content", where)
	}
	if err := readContent(craw, origin, where+".content", &r.Input); err != nil {
		return nil, err
	}
	if cfg, ok := o.Take("embedContentConfig"); ok {
		r.HasConfig = true
		if err := readConfig(cfg, where+".embedContentConfig", &r.Config); err != nil {
			return nil, err
		}
		r.Input.Title = r.Config.Title
	}
	// the guide's REST samples write taskType and output_dimensionality at the request's top level:
	// read there where embedContentConfig does not state them (a value the config would not take stays
	// a kept member)
	back := map[string]json.RawMessage{}
	for _, name := range topMembers {
		if !o.Has(name) || name == "taskType" && r.Config.TaskType != "" || name == "outputDimensionality" && r.Config.OutputDimensionality != nil {
			continue
		}
		spelled := ""
		for _, n := range o.RestNames() {
			if gc.Camel(n) == name {
				spelled = n
			}
		}
		v, ok := o.Take(name)
		if !ok {
			continue
		}
		t := bytes.TrimSpace(v)
		switch name {
		case "taskType":
			if s, good := jsonscan.String(t); good && PurposeWord(s) != "" {
				r.Config.TaskType = s
				r.Config.Top = append(r.Config.Top, name)
				continue
			}
		case "outputDimensionality":
			if n, good := jsonscan.Int(t); good {
				r.Config.OutputDimensionality = &n
				r.Config.Top = append(r.Config.Top, name)
				continue
			}
		}
		back[spelled] = v
	}
	r.Rest = o.Rest()
	for k, v := range back {
		if r.Rest == nil {
			r.Rest = map[string]json.RawMessage{}
		}
		r.Rest[k] = v
	}
	if len(r.Config.Top) > 0 {
		b, _ := json.Marshal(r.Config.Top)
		r.Input.Extra.Set(origin, "@"+TopMark, b)
	}
	return r, nil
}

func readContent(raw json.RawMessage, origin, where string, in *neutral.EmbeddingInput) error {
	o, err := gc.Parse(raw, where)
	if err != nil {
		return err
	}
	if praw, ok := o.Take("parts"); ok {
		t := bytes.TrimSpace(praw)
		if len(t) == 0 || t[0] != '[' {
			return fmt.Errorf("%s.parts is not an array", where)
		}
		var perr error
		_, err := jsonscan.Elements(t, 0, func(s, e int) bool {
			p, err := readPart(t[s:e], origin, fmt.Sprintf("%s.parts[%d]", where, len(in.Parts)))
			if err != nil {
				perr = err
				return false
			}
			in.Parts = append(in.Parts, p)
			return true
		})
		if perr != nil {
			return perr
		}
		if err != nil {
			return fmt.Errorf("%s.parts: %w", where, err)
		}
	}
	if rest := o.Rest(); rest != nil {
		b, _ := json.Marshal(rest)
		in.Extra.Set(origin, "content", b)
	}
	return nil
}

// readPart reads a Part: text, inlineData, fileData; a part with none of them is opaque (Raw).
func readPart(raw json.RawMessage, origin, where string) (neutral.Part, error) {
	o, err := gc.Parse(raw, where)
	if err != nil {
		return neutral.Part{}, err
	}
	var p neutral.Part
	switch {
	case o.Has("text"):
		s, _, err := o.String("text")
		if err != nil {
			return p, fmt.Errorf("%s: %w", where, err)
		}
		p = neutral.Part{Type: neutral.PartText, Text: s}
	case o.Has("inlineData") || o.Has("fileData"):
		key := "inlineData"
		if o.Has("fileData") {
			if o.Has("inlineData") {
				return p, fmt.Errorf("%s has both inlineData and fileData", where)
			}
			key = "fileData"
		}
		mraw, _ := o.Take(key)
		m, rest, err := readMedia(key, mraw, where+"."+key)
		if err != nil {
			return p, err
		}
		p = neutral.Part{Type: MediaType(m.MIMEType), Media: m}
		if rest != nil {
			b, _ := json.Marshal(rest)
			p.Extra.Set(origin, key, b)
		}
		if lr, ok := o.Take("mediaResolution"); ok {
			if d, ok := detailOf(lr); ok {
				m.Detail = d
			} else {
				p.Extra.Set(origin, "mediaResolution", lr)
			}
		}
	default:
		return neutral.Part{Type: neutral.PartOpaque, Raw: append(json.RawMessage(nil), bytes.TrimSpace(raw)...), Origin: origin}, nil
	}
	for k, v := range o.Rest() {
		p.Extra.Set(origin, k, v)
	}
	return p, nil
}

func detailOf(raw json.RawMessage) (string, bool) {
	o, err := gc.Parse(raw, "mediaResolution")
	if err != nil {
		return "", false
	}
	s, ok, err := o.String("level")
	if err != nil || !ok || o.Rest() != nil || !strings.HasPrefix(s, mediaPrefix) {
		return "", false
	}
	l := strings.ToLower(strings.TrimPrefix(s, mediaPrefix))
	if _, ok := mediaLevel(l); !ok {
		return "", false
	}
	return l, true
}

// readMedia reads a Blob or a FileData; rest holds its members the neutral form does not model.
func readMedia(kind string, raw json.RawMessage, where string) (*neutral.Media, map[string]json.RawMessage, error) {
	o, err := gc.Parse(raw, where)
	if err != nil {
		return nil, nil, err
	}
	m := &neutral.Media{}
	if m.MIMEType, _, err = o.String("mimeType"); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", where, err)
	}
	if m.Filename, _, err = o.String("displayName"); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", where, err)
	}
	if kind == "inlineData" {
		s, _, err := o.String("data")
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", where, err)
		}
		d, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			if d, err = base64.URLEncoding.DecodeString(s); err != nil {
				return nil, nil, fmt.Errorf("%s.data: %w", where, err)
			}
		}
		if d == nil {
			d = []byte{}
		}
		m.Data = d
	} else {
		u, ok, err := o.String("fileUri")
		if err != nil || !ok {
			return nil, nil, fmt.Errorf("%s needs its fileUri", where)
		}
		if FilesAPI(u) {
			m.FileID = u
		} else {
			m.URL = u
		}
	}
	return m, o.Rest(), nil
}

// FilesAPI reports whether a URI names a file the Files API stored
// (https://generativelanguage.googleapis.com/v1beta/files/{id}).
func FilesAPI(uri string) bool {
	rest, ok := strings.CutPrefix(uri, "https://generativelanguage.googleapis.com/")
	return ok && strings.Contains("/"+rest, "/files/")
}

// MediaType is the neutral part type of a MIME type.
func MediaType(mime string) neutral.PartType {
	switch {
	case strings.HasPrefix(mime, "image/"):
		return neutral.PartImage
	case strings.HasPrefix(mime, "audio/"):
		return neutral.PartAudio
	case strings.HasPrefix(mime, "video/"):
		return neutral.PartVideo
	case mime == "application/pdf" || strings.HasPrefix(mime, "text/"):
		return neutral.PartDocument
	}
	return neutral.PartFile
}

func readConfig(raw json.RawMessage, where string, c *Config) error {
	o, err := gc.Parse(raw, where)
	if err != nil {
		return err
	}
	if c.Title, _, err = o.String("title"); err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	if v, ok := o.Take("taskType"); ok {
		s, good := jsonscan.String(v)
		if good && PurposeWord(s) != "" {
			c.TaskType = s
		} else {
			keep(&c.Kept, "taskType", v)
		}
	}
	if v, ok := o.Take("autoTruncate"); ok {
		switch string(bytes.TrimSpace(v)) {
		case "true":
			t := true
			c.AutoTruncate = &t
		case "false":
			f := false
			c.AutoTruncate = &f
		default:
			return fmt.Errorf("%s.autoTruncate is not a boolean", where)
		}
	}
	if v, ok := o.Take("outputDimensionality"); ok {
		n, good := jsonscan.Int(bytes.TrimSpace(v))
		if !good {
			return fmt.Errorf("%s.outputDimensionality is not an integer", where)
		}
		c.OutputDimensionality = &n
	}
	for k, v := range o.Rest() {
		keep(&c.Kept, k, v)
	}
	return nil
}

func keep(m *map[string]json.RawMessage, k string, v json.RawMessage) {
	if *m == nil {
		*m = map[string]json.RawMessage{}
	}
	(*m)[k] = v
}

// ---------------------------------------------------------------- usage

// ReadUsage reads EmbeddingUsageMetadata: promptTokenCount is the input tokens (reported where present),
// promptTokenDetails splits them by modality (gc.ModalityCounts); other members stay in Extra under
// origin; Raw is the object. A count that is no count is left out and recorded in Usage.Unread
// ("promptTokenCount", "promptTokenDetails.0.tokenCount"), standing for InputTokens or the modality's key
// of InputByModality, kept in Extra as it came, as is a modality
// list not read as it came. An error is only for an object that cannot be read.
func ReadUsage(raw json.RawMessage, origin string) (*neutral.Usage, error) {
	o, err := gc.Parse(raw, "usageMetadata")
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{Raw: raw}
	if v, ok := o.Take("promptTokenCount"); ok {
		if !wire.ReadCount(u, o.Spelling("promptTokenCount"), bytes.TrimSpace(v), &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens)) {
			u.Extra.Set(origin, "promptTokenCount", v)
		}
	}
	if v, ok := o.Take("promptTokenDetails"); ok {
		m, exact := gc.ModalityCounts(u, o.Spelling("promptTokenDetails"), v, neutral.UsageInputByModality)
		u.InputByModality = m
		if !exact {
			u.Extra.Set(origin, "promptTokenDetails", v)
		}
	}
	for k, v := range o.Rest() {
		u.Extra.Set(origin, k, v)
	}
	return u, nil
}

// AppendUsage appends an EmbeddingUsageMetadata object: promptTokenCount where u states InputTokens
// (neutral.Usage.States). EmbeddingUsageMetadata marks no member required, nor the response its
// usageMetadata (https://aistudio.google.com/api-reference/embeddings/embed-content.md and
// batch-embed-contents.md, checked 2026-11-22): a count not stated is left out, no loss. A count kept in Extra (one ReadUsage could not
// read) is written as it came, never as 0, and so is a modality list kept there where its counts are u's
// or u has counts it could not read; a modality count below 0 is left out.
func AppendUsage(dst []byte, u *neutral.Usage, origin string) []byte {
	// a kept list holds no readable count u names unread (gc.UnstatedLists)
	ex := gc.UnstatedLists(u, u.Extra.Of(origin), gc.CountList{Name: "promptTokenDetails", Key: "modality", Count: "tokenCount",
		Map: neutral.UsageInputByModality, Of: gc.ModalityKey})
	w := gc.WriterOn(dst)
	w.S("{")
	var built []string
	if _, kept := ex["promptTokenCount"]; !kept && u.States(neutral.CountOf(neutral.UsageInputTokens)) && u.InputTokens >= 0 {
		w.Key("promptTokenCount")
		w.Int(u.InputTokens)
		built = append(built, "promptTokenCount")
	}
	asCame := false
	if r, kept := ex["promptTokenDetails"]; kept {
		m, _ := gc.ModalityCounts(nil, "promptTokenDetails", r, "")
		asCame = len(u.Unread) > 0 || maps.Equal(m, u.InputByModality)
	}
	if !asCame {
		built = append(built, "promptTokenDetails")
		if by := gc.NonNegative(u.InputByModality); len(by) > 0 {
			w.Key("promptTokenDetails")
			b, _ := json.Marshal(gc.ModalityList(by))
			w.B(b)
		}
	}
	w.Merge(ex, built...)
	w.S("}")
	return w.Bytes()
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
