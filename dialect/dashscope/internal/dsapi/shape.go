package dsapi

import (
	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/neutral"
)

// Form is one wire form of a request: its name, and the request field (a dotted path, as catalog
// request_fields name fields) that only that form carries.
type Form struct {
	Name, Field string
}

// Shape picks the form a request is written in, where one endpoint has several for the same thing
// (input.media or the older input.img_url; images or base_image_url): the first form whose field the
// catalog model's request_fields says the model takes. Without a model, or where the model says nothing
// of any form, the form a request decoded from this dialect came in (the codec's marker, so it encodes
// back as it came); "" when neither says, and the codec writes its default form.
func Shape(m *catalog.Model, x neutral.Extra, dialect, marker string, forms ...Form) string {
	if m != nil {
		for _, f := range forms {
			if takes, known := m.Field(f.Field); known && takes {
				return f.Name
			}
		}
	}
	return mediawire.Mark(x, dialect, marker)
}
