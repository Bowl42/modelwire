package neutral

// Listing jobs: the account's jobs of one kind (video tasks, asynchronous tasks), with their states.

// JobQuery asks for a page of jobs.
type JobQuery struct {
	// Status keeps only jobs in that state.
	Status JobStatus `json:"status,omitempty"`
	// IDs keeps only those jobs.
	IDs []string `json:"ids,omitempty"`
	// Model keeps only the jobs of that model.
	Model string `json:"model,omitempty"`
	Page  *Page  `json:"page,omitempty"`
	Extra Extra  `json:"extra,omitempty"`
}

// JobPage is a page of jobs.
type JobPage struct {
	Jobs []ListedJob `json:"jobs"`
	// Total is the number of jobs the query matches in all, when the API says.
	Total *int `json:"total,omitempty"`
	// HasMore says more pages follow; Next is the next page's cursor, when the API gives one.
	HasMore bool   `json:"has_more,omitempty"`
	Next    string `json:"next,omitempty"`
	Origin  string `json:"origin,omitempty"`
	Extra   Extra  `json:"extra,omitempty"`
}

// ListedJob is a job as a list shows it: its state, model and times. Its outputs are read by polling it.
type ListedJob struct {
	Job
	Model string `json:"model,omitempty"`
	// Created and Updated are Unix times, as the API gives them (seconds, or milliseconds where it
	// counts so: Extra says).
	Created int64 `json:"created,omitempty"`
	Updated int64 `json:"updated,omitempty"`
	Extra   Extra `json:"extra,omitempty"`
}

// Cancellation is the answer to a cancel request that succeeded: the job was cancelled before it
// finished, or, on APIs whose cancel also removes finished jobs, its record was deleted.
type Cancellation struct {
	// ID is the job, as the answer names it, else as the request named it.
	ID string `json:"id"`
	// Done is what the cancel did, where the answer says.
	Done   CancelOutcome `json:"done,omitempty"`
	Origin string        `json:"origin,omitempty"`
	Extra  Extra         `json:"extra,omitempty"`
}

// CancelOutcome is what a cancel request did to a job.
type CancelOutcome string

const (
	CancelCancelled CancelOutcome = "cancelled" // stopped before it finished
	CancelDeleted   CancelOutcome = "deleted"   // it had finished; its record was removed
)
