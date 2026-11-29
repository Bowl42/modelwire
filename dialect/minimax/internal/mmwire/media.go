package mmwire

import (
	"strings"

	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/neutral"
)

// FilePrefix is how MiniMax's media fields name an uploaded file: mm_file://{file_id}.
const FilePrefix = "mm_file://"

// ParseMedia reads a media field: a URL, a data: URL, or mm_file://{file_id}.
func ParseMedia(s string) neutral.Media {
	if id, ok := strings.CutPrefix(s, FilePrefix); ok {
		return neutral.Media{FileID: id}
	}
	return dataurl.Parse(s)
}

// Media renders media for such a field.
func Media(m neutral.Media) string {
	if m.FileID != "" {
		return FilePrefix + m.FileID
	}
	return dataurl.Of(m)
}
