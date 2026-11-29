package dialect

import (
	"fmt"

	"github.com/Bowl42/modelwire/catalog"
)

// layer returns a model view with the capabilities callers state over its facts: the overlay's
// (Model.Overlay), then the caller's (WithCapabilities), which win where both name a path. The view itself
// is not changed.
func layer(m *catalog.Model, caps catalog.Capabilities) (*catalog.Model, error) {
	if m.Overlay != nil && len(m.Overlay.Capabilities) > 0 {
		v, err := m.Overlay.Capabilities.Apply(m)
		if err != nil {
			return nil, fmt.Errorf("dialect: overlay of %s: %w", m.ID, err)
		}
		m = v
	}
	if len(caps) > 0 {
		v, err := caps.Apply(m)
		if err != nil {
			return nil, fmt.Errorf("dialect: %w", err)
		}
		m = v
	}
	return m, nil
}

// statedBy is who states a capability path over the catalog for this target, under any spelling of the
// path (catalog.CanonicalCapability): RefCaller (WithCapabilities), which wins over RefOverlay (the
// model's overlay), or empty: the catalog.
func (c *encodeConfig) statedBy(fact string) string {
	if _, ok := c.caps.States(fact); ok {
		return RefCaller
	}
	if m := c.enc.Model; m != nil && m.Overlay != nil {
		if _, ok := m.Overlay.Capabilities.States(fact); ok {
			return RefOverlay
		}
	}
	return ""
}
