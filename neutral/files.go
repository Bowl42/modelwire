package neutral

// Stored resources: files uploaded for later requests, batch jobs, and the list of models an account
// sees. One request type per resource carries every operation on it (Operation says which), as one
// response type carries what each answers.

// ResourceOperation says what a request does to a stored resource.
type ResourceOperation string

const (
	OpCreate  ResourceOperation = "create"  // upload a file, start a batch
	OpGet     ResourceOperation = "get"     // read one by ID
	OpList    ResourceOperation = "list"    // read a page
	OpDelete  ResourceOperation = "delete"  // remove one by ID
	OpCancel  ResourceOperation = "cancel"  // stop a running batch
	OpContent ResourceOperation = "content" // download a file's bytes
	OpUpdate  ResourceOperation = "update"  // change a batch's name or description
	OpResume  ResourceOperation = "resume"  // restart a stopped or failed batch
)

// Page asks for one page of a list.
type Page struct {
	Limit *int `json:"limit,omitempty"`
	// Number is the page to read, counting from 1, on APIs that page by number.
	Number *int `json:"number,omitempty"`
	// After and Before are cursors: the id (or token) the page starts after or ends before.
	After  string `json:"after,omitempty"`
	Before string `json:"before,omitempty"`
	// Order is asc or desc, by creation time.
	Order string `json:"order,omitempty"`
}

// ---------------------------------------------------------------- files

// FileRequest is an operation on files.
type FileRequest struct {
	Operation ResourceOperation `json:"operation"`
	// ID names the file for get, delete and content.
	ID string `json:"id,omitempty"`
	// File is what create uploads: bytes with Filename and MIMEType, or a URL the API fetches.
	File *Media `json:"file,omitempty"`
	// Purpose is what the file is for, in the API's words (user_data, batch, assistants, ...); on list,
	// the purpose to filter by.
	Purpose string `json:"purpose,omitempty"`
	// ExpiresAt is the Unix time the file is to be deleted; ExpiresAfter the seconds after its creation,
	// on APIs that take that instead.
	ExpiresAt    int64 `json:"expires_at,omitempty"`
	ExpiresAfter *int  `json:"expires_after,omitempty"`
	Page         *Page `json:"page,omitempty"`
	Extra        Extra `json:"extra,omitempty"`
}

// FileResponse answers a file operation: the file (create, get, delete), a page of files (list), or the
// file's bytes (content).
type FileResponse struct {
	Files []File `json:"files,omitempty"`
	// HasMore says a list has more pages; Next is the cursor of the next one, when the API gives it.
	HasMore bool   `json:"has_more,omitempty"`
	Next    string `json:"next,omitempty"`
	// Deleted is set when a delete succeeded.
	Deleted bool `json:"deleted,omitempty"`
	// Content is a downloaded file.
	Content *Media `json:"content,omitempty"`
	Origin  string `json:"origin,omitempty"`
	Extra   Extra  `json:"extra,omitempty"`
}

// File is a stored file.
type File struct {
	ID       string `json:"id"`
	Filename string `json:"filename,omitempty"`
	MIMEType string `json:"mime_type,omitempty"`
	Purpose  string `json:"purpose,omitempty"`
	Bytes    *int64 `json:"bytes,omitempty"`
	// CreatedAt and ExpiresAt are Unix times.
	CreatedAt int64 `json:"created_at,omitempty"`
	ExpiresAt int64 `json:"expires_at,omitempty"`
	// Status is the API's own processing state (uploaded, processing, processed, active, failed, ...);
	// Error says why processing failed.
	Status string `json:"status,omitempty"`
	Error  *Error `json:"error,omitempty"`
	// URL downloads the file, where the API gives one.
	URL string `json:"url,omitempty"`
	// Downloadable says whether the API serves the file's content.
	Downloadable *bool `json:"downloadable,omitempty"`
	Extra        Extra `json:"extra,omitempty"`
}

// ---------------------------------------------------------------- batches

// BatchRequest is an operation on batch jobs: many requests of one kind run together, off line, at a
// lower price.
type BatchRequest struct {
	Operation ResourceOperation `json:"operation"`
	// ID names the batch for get, update, cancel, resume and delete.
	ID string `json:"id,omitempty"`
	// Model runs the batch, on APIs that name it for the whole batch.
	Model string `json:"model,omitempty"`
	// Name and Description label the batch.
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	// Input is the JSONL file of requests: a file id, or a storage location (URL) the API reads;
	// Output is where the API writes the results, on APIs the caller tells.
	Input  *Media `json:"input,omitempty"`
	Output *Media `json:"output,omitempty"`
	// Endpoint is the API path every request of the batch goes to (/v1/chat/completions).
	Endpoint string `json:"endpoint,omitempty"`
	// Window is how long the batch may run (24h, 1d).
	Window   string            `json:"window,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"`
	Page     *Page             `json:"page,omitempty"`
	Extra    Extra             `json:"extra,omitempty"`
}

// BatchResponse answers a batch operation: the batch, or a page of batches.
type BatchResponse struct {
	// Operation is the operation answered, where the answer says (an empty answer to update, cancel or
	// delete looks alike otherwise).
	Operation ResourceOperation `json:"operation,omitempty"`
	Batches   []Batch           `json:"batches,omitempty"`
	HasMore   bool              `json:"has_more,omitempty"`
	Next      string            `json:"next,omitempty"`
	Origin    string            `json:"origin,omitempty"`
	Extra     Extra             `json:"extra,omitempty"`
}

// Batch is a batch job.
type Batch struct {
	Job
	Model       string `json:"model,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	Endpoint    string `json:"endpoint,omitempty"`
	Window      string `json:"window,omitempty"`
	// Input, Output and Errors are the request file, the results and the failed requests' file.
	Input  *Media `json:"input,omitempty"`
	Output *Media `json:"output,omitempty"`
	Errors *Media `json:"errors,omitempty"`
	// Counts are the requests in the batch: total, completed, failed.
	Counts *BatchCounts `json:"counts,omitempty"`
	// CreatedAt and CompletedAt are Unix times.
	CreatedAt   int64             `json:"created_at,omitempty"`
	CompletedAt int64             `json:"completed_at,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	Usage       *Usage            `json:"usage,omitempty"`
	Extra       Extra             `json:"extra,omitempty"`
}

// BatchCounts counts a batch's requests.
type BatchCounts struct {
	Total     int `json:"total"`
	Completed int `json:"completed"`
	Failed    int `json:"failed"`
}
