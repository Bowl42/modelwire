package neutral

// UsageStatus says how complete the usage figures of a response are.
// It is separate from pricing: an assessment can price every quantity it was
// given while the quantities themselves were partial or estimated.
type UsageStatus string

// The usage statuses.
const (
	// UsageReported: the upstream reported the usage in full.
	UsageReported UsageStatus = "reported"
	// UsagePartial: the upstream reported some usage, but not all of it (a stream that ended before its
	// final usage event, or counts it stated that could not be read: Usage.Unread, left out of the
	// counts).
	UsagePartial UsageStatus = "partial"
	// UsageEstimated: the usage was estimated by the caller, not reported.
	UsageEstimated UsageStatus = "estimated"
	// UsageUnavailable: no usage is known.
	UsageUnavailable UsageStatus = "unavailable"
	// UsageUnreadable: the upstream reported usage that could not be read at all (its usage member is not
	// an object, or not JSON): nothing of it is read, and the upstream's own object is the record.
	UsageUnreadable UsageStatus = "unreadable"
)
