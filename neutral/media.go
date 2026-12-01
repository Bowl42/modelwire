package neutral

// Media requests: image generation and edits, and video jobs. They follow the conventions of the package: nil or empty means not set, names the catalog
// defines are the catalog's words, and fields a dialect has that these types do not model stay in Extra
// under the dialect's name.

// MediaRole is the part an input plays in a media request.
type MediaRole string

const (
	// RoleSource is what the request works on: the image or video to edit or extend, the speech a
	// video is made to.
	RoleSource MediaRole = "source"
	// RoleReference guides the output's subject, style or identity without being edited itself.
	RoleReference MediaRole = "reference"
	// RoleMask marks with transparent pixels where an image edit may change the source.
	RoleMask MediaRole = "mask"
	// RoleMarkup is an overlay drawn on the source to point at what to change.
	RoleMarkup MediaRole = "markup"
	// RoleFirstFrame and RoleLastFrame pin a video's first and last frame; RoleKeyframe pins a frame at
	// MediaInput.At.
	RoleFirstFrame MediaRole = "first_frame"
	RoleLastFrame  MediaRole = "last_frame"
	RoleKeyframe   MediaRole = "keyframe"
	// RoleUnspecified is an input whose part neither the wire nor the catalog says (a list of images
	// whose meaning depends on a model the catalog does not describe); an encoder of the same dialect
	// writes it back where it came from, others leave it out.
	RoleUnspecified MediaRole = "unspecified"
)

// MediaInput is one media item a request carries, with its role.
type MediaInput struct {
	Role MediaRole `json:"role"`
	// Kind is the modality: image, video or audio.
	Kind  string `json:"kind"`
	Media Media  `json:"media"`
	// Voice is a voice the API knows, in place of Media (a reference voice for video).
	Voice *VoiceRef `json:"voice,omitempty"`
	// At is the time in seconds of the output a keyframe pins.
	At *float64 `json:"at,omitempty"`
	// Name labels the input where the API names its inputs (a foreground mask).
	Name  string `json:"name,omitempty"`
	Extra Extra  `json:"extra,omitempty"`
}

// Inputs returns the inputs with a role, in order.
func Inputs(in []MediaInput, role MediaRole) []MediaInput {
	var out []MediaInput
	for _, x := range in {
		if x.Role == role {
			out = append(out, x)
		}
	}
	return out
}

// Delivery says how an API returns generated media.
type Delivery string

const (
	DeliverData Delivery = "data" // inline bytes (base64 on the wire)
	DeliverURL  Delivery = "url"  // a URL to download from
)

// ---------------------------------------------------------------- images

// ImageRequest generates images from a prompt, or edits the source images in Inputs.
type ImageRequest struct {
	Model  string `json:"model,omitempty"`
	Prompt string `json:"prompt"`
	// Inputs are the source images, mask, markup and references.
	Inputs []MediaInput `json:"inputs,omitempty"`
	// N is the number of images to make.
	N *int `json:"n,omitempty"`
	// Size is WIDTHxHEIGHT or auto; AspectRatio (W:H) and Resolution (1k, 2K, ...) choose the size
	// instead on APIs that take them.
	Size        string `json:"size,omitempty"`
	AspectRatio string `json:"aspect_ratio,omitempty"`
	Resolution  string `json:"resolution,omitempty"`
	Quality     string `json:"quality,omitempty"`
	// Format is the output file format (png, jpeg, webp, gif, svg).
	Format string `json:"format,omitempty"`
	// Compression is the jpeg or webp compression level, 0-100.
	Compression *int   `json:"compression,omitempty"`
	Background  string `json:"background,omitempty"`
	// Moderation is the content-filter level (auto, low).
	Moderation string `json:"moderation,omitempty"`
	// PartialImages is the number of partial images to stream before the final one.
	PartialImages *int   `json:"partial_images,omitempty"`
	Seed          *int64 `json:"seed,omitempty"`
	// Deliver asks for inline data or URLs, on APIs that let the request choose.
	Deliver Delivery `json:"deliver,omitempty"`
	Stream  bool     `json:"stream,omitempty"`
	// Deferred asks the API to answer with a job to poll instead of the images.
	Deferred bool   `json:"deferred,omitempty"`
	User     string `json:"user,omitempty"`
	Extra    Extra  `json:"extra,omitempty"`
}

// Image is one generated image.
type Image struct {
	Media Media `json:"media"`
	// RevisedPrompt is the prompt the API rewrote the request's into, when it says.
	RevisedPrompt string `json:"revised_prompt,omitempty"`
	Extra         Extra  `json:"extra,omitempty"`
}

// ImageResponse is the images a request made, or the job making them.
type ImageResponse struct {
	// Created is the Unix time the API made the images.
	Created int64   `json:"created,omitempty"`
	Model   string  `json:"model,omitempty"`
	Images  []Image `json:"images,omitempty"`
	// Size, Quality, Format and Background are the settings the API says it used.
	Size       string `json:"size,omitempty"`
	Quality    string `json:"quality,omitempty"`
	Format     string `json:"format,omitempty"`
	Background string `json:"background,omitempty"`
	// Job is set for a deferred request: its state, and the error a failed one ended with.
	Job    *Job   `json:"job,omitempty"`
	Usage  *Usage `json:"usage,omitempty"`
	Origin string `json:"origin,omitempty"`
	Extra  Extra  `json:"extra,omitempty"`
}

// ImageEventType names an image stream event.
type ImageEventType string

const (
	// ImagePartial carries a partial image, Index counting from 0.
	ImagePartial ImageEventType = "partial"
	// ImageText carries text the API streams while it writes an image (SVG source).
	ImageText ImageEventType = "text"
	// ImageCompleted carries a final image and the usage.
	ImageCompleted ImageEventType = "completed"
	ImageError     ImageEventType = "error"
)

// ImageEvent is one event of a streamed image request.
type ImageEvent struct {
	Type  ImageEventType `json:"type"`
	Index int            `json:"index,omitempty"`
	Image *Image         `json:"image,omitempty"`
	Text  string         `json:"text,omitempty"`
	// Created, Size, Quality, Format, Background as the event states them.
	Created    int64  `json:"created,omitempty"`
	Size       string `json:"size,omitempty"`
	Quality    string `json:"quality,omitempty"`
	Format     string `json:"format,omitempty"`
	Background string `json:"background,omitempty"`
	Usage      *Usage `json:"usage,omitempty"`
	Error      *Error `json:"error,omitempty"`
	Extra      Extra  `json:"extra,omitempty"`
}

// ---------------------------------------------------------------- jobs

// JobStatus is the state of an asynchronous job.
type JobStatus string

const (
	JobPending   JobStatus = "pending"   // accepted, not started
	JobRunning   JobStatus = "running"   // in progress
	JobCompleted JobStatus = "completed" // the output is ready
	JobFailed    JobStatus = "failed"
	JobCancelled JobStatus = "cancelled"
	JobExpired   JobStatus = "expired" // the output is no longer available
)

// Job is an asynchronous request the API runs in the background.
type Job struct {
	ID     string    `json:"id"`
	Status JobStatus `json:"status,omitempty"`
	// Detail is the dialect's own status word.
	Detail string `json:"detail,omitempty"`
	// Progress is the percentage done, when the API says.
	Progress *int `json:"progress,omitempty"`
	// Error is why a failed job failed.
	Error *Error `json:"error,omitempty"`
	// ExpiresAt is the Unix time the output stops being available, when the API says.
	ExpiresAt int64 `json:"expires_at,omitempty"`
	// Output is the storage location the API writes the job's outputs under, on APIs where the caller
	// chooses it (Bedrock's S3 output location), as the API reports it.
	Output *Media `json:"output,omitempty"`
}

// ---------------------------------------------------------------- video

// VideoOperation says what a video request does.
type VideoOperation string

const (
	VideoGenerate VideoOperation = "generate" // from a prompt, images or references
	VideoEdit     VideoOperation = "edit"     // change the source video
	VideoExtend   VideoOperation = "extend"   // continue the source video
	// VideoRegenerate makes a finished video again at a higher resolution, from its source (RoleSource)
	// and the inputs that made it.
	VideoRegenerate VideoOperation = "regenerate"
	// VideoRevisePrompt runs the API's prompt enhancement on the request alone: the job's output is the
	// enhanced prompt (VideoJob.RevisedPrompt), not a video.
	VideoRevisePrompt VideoOperation = "revise_prompt"
)

// VideoRequest starts a video job.
type VideoRequest struct {
	Model string `json:"model,omitempty"`
	// Operation is generate when empty.
	Operation VideoOperation `json:"operation,omitempty"`
	Prompt    string         `json:"prompt,omitempty"`
	// Inputs are the source video, frame and keyframe images, and references (images, videos, audio,
	// voices).
	Inputs []MediaInput `json:"inputs,omitempty"`
	// Seconds is the length to generate (for extend, the added length). AutoSeconds leaves the length to
	// the model, which may follow an input video (OpenRouter's and Ark's duration -1); Seconds is then
	// nil.
	Seconds     *float64 `json:"seconds,omitempty"`
	AutoSeconds bool     `json:"auto_seconds,omitempty"`
	AspectRatio string   `json:"aspect_ratio,omitempty"`
	Resolution  string   `json:"resolution,omitempty"`
	Size        string   `json:"size,omitempty"`
	// Audio asks for a soundtrack, on models that make one.
	Audio *bool  `json:"audio,omitempty"`
	Seed  *int64 `json:"seed,omitempty"`
	// Output is the storage location (an s3:// URL) the API writes the outputs under, on APIs where the
	// caller chooses it.
	Output *Media `json:"output,omitempty"`
	User   string `json:"user,omitempty"`
	Extra  Extra  `json:"extra,omitempty"`
}

// VideoJob is a video job: the answer to the request that started it and to each poll.
type VideoJob struct {
	Job
	Model string `json:"model,omitempty"`
	// Videos are the outputs of a completed job.
	Videos []Video `json:"videos,omitempty"`
	// RevisedPrompt is the output of a completed prompt-enhancement job (VideoRevisePrompt).
	RevisedPrompt string `json:"revised_prompt,omitempty"`
	Usage         *Usage `json:"usage,omitempty"`
	Origin        string `json:"origin,omitempty"`
	Extra         Extra  `json:"extra,omitempty"`
}

// Video is one generated video.
type Video struct {
	Media   Media    `json:"media"`
	Seconds *float64 `json:"seconds,omitempty"`
	Extra   Extra    `json:"extra,omitempty"`
}
