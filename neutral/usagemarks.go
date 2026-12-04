package neutral

// UsageMarks are what a dialect notes of a usage it read that its counts cannot say, for writing it
// again as it came: a member the upstream left out (a count, a details object: left out is not a count
// of 0), a form it wrote one in. Of names the dialect, Bits are its own marks: each dialect's package
// names them, and only it reads them (another dialect's encoder writes the usage from its counts). The
// zero value notes nothing.
type UsageMarks struct {
	Of   string `json:"of"`
	Bits uint32 `json:"bits"`
}

// Has reports whether the dialect of noted mark.
func (m UsageMarks) Has(of string, mark uint32) bool { return m.Of == of && m.Bits&mark != 0 }

// Set notes mark of the dialect of; marks of another dialect are given up.
func (m *UsageMarks) Set(of string, mark uint32) {
	if m.Of != of {
		*m = UsageMarks{Of: of}
	}
	m.Bits |= mark
}

// merge adds b's marks: of one dialect, both's; else b's where it has any.
func (m *UsageMarks) merge(b UsageMarks) {
	switch {
	case b.Of == "":
	case m.Of == b.Of:
		m.Bits |= b.Bits
	default:
		*m = b
	}
}
