package wire

import "github.com/Bowl42/modelwire/neutral"

// VideoIssues reports, for a video request, a length left to the model (AutoSeconds) with a length set
// too, and on a codec that takes no such length (AutoSeconds), the same way for every dialect: package
// dialect adds them to its codec's own.
func VideoIssues(codec any, r *neutral.VideoRequest, d *Diagnosis) {
	if !r.AutoSeconds {
		return
	}
	if r.Seconds != nil {
		d.Add(Issue{Code: "seconds_conflict", Kind: Invalid, Scope: ScopeDialect, Path: "auto_seconds",
			Message: "a length is set and left to the model at once",
			Actions: []Action{removeAs("remove_auto", "auto_seconds"), removeAs("remove_seconds", "seconds")}})
	}
	if _, ok := codec.(AutoSeconds); !ok {
		d.Add(Unrep("field_unrepresentable", "auto_seconds", ImpactChangesGenerationControl,
			"the API takes no length the model chooses; without it the model's default length applies"))
	}
}

// removeAs is Remove of path, named key: alternatives of one issue that remove different settings.
func removeAs(key, path string) Action {
	a := Remove(ImpactChangesGenerationControl, path)
	a.Key = key
	return a
}
