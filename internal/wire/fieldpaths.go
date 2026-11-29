package wire

import (
	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// FieldPath is one request field of a codec's dialect as a neutral request carries it: what lets the
// defaults of two dialects be compared on neutral paths and neutral values (dialect.WithSourceDefaults),
// never on wire names or words.
type FieldPath struct {
	// Path is the path of the neutral request the field is written from (output, output.sample_rate,
	// voice.ref.id, speed), as an Edit addresses it. The field is left out when the value there is absent
	// or zero.
	Path string
	// Field is the wire field as the catalog's field defaults name it for the dialect (response_format,
	// audio_setting.sample_rate).
	Field string
	// Format marks a field that governs the output's format (an audio format, a sample rate): setting it
	// changes the output format (ImpactChangesOutputFormat), any other field its representation.
	Format bool
	// Value turns a wire value of the field (a catalog default as JSON reads it: a string, a float64, a
	// bool) into the neutral value at Path, by the facts of the model viewed for the dialect (m; nil where
	// none is known) and the dialect's documented tables: a format word becomes its neutral.AudioFormat
	// description. ok is false for a value whose neutral meaning is not known. Nil: the wire value is the
	// neutral value as it is.
	Value func(v any, m *catalog.Model) (any, bool)
}

// FieldPaths is implemented by codecs that state their table of request fields: the fields whose defaults
// Check compares with a source context's (dialect.WithSourceDefaults). A field the table does not name is
// not compared.
type FieldPaths interface {
	FieldPaths() []FieldPath
}

// OutputFormatValue is a FieldPath.Value for a dialect's output format field: a wire value is what the
// model view's audio.output_formats entry for it describes (catalog.AudioFormatEntry.Describe), else
// what the dialect's documented table says (table; nil: none); ok false where neither knows the value.
func OutputFormatValue(table func(value string) (neutral.AudioFormat, bool)) func(any, *catalog.Model) (any, bool) {
	return func(v any, m *catalog.Model) (any, bool) {
		s, ok := v.(string)
		if !ok || s == "" {
			return nil, false
		}
		if m != nil {
			if e, ok := m.Audio.OutputFormat(s); ok {
				return e.Describe(nil), true
			}
		}
		if table != nil {
			if f, ok := table(s); ok {
				return f, true
			}
		}
		return nil, false
	}
}
