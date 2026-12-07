package catalog

import (
	"encoding/json"
	"math/big"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/neutral"
)

// The blocks below describe what a model produces and takes beyond text: images and video (audio is in
// audio.go), and the request fields (parameters) a media API takes.

// Image is what the model reads and makes of images.
type Image struct {
	MaxInputImages *int   `json:"max_input_images,omitempty"`
	MaxRequestSize string `json:"max_request_size,omitempty"`
	MaxInputSize   string `json:"max_input_size,omitempty"`
	MaxInputSizeOf string `json:"max_input_size_of,omitempty"` // base64, file
	// MaxInputSizes is the largest input image by input form; MaxTotalInputSizes the largest total of one
	// request's input images by input form.
	MaxInputSizes      map[string]string `json:"max_input_sizes,omitempty"`
	MaxTotalInputSizes map[string]string `json:"max_total_input_sizes,omitempty"`
	InputForms         []string          `json:"input_forms,omitempty"`
	InputFormats       []string          `json:"input_formats,omitempty"`
	// InputEdgePx, InputPixels and InputAspectRatio bound an input image's edges, pixels and shape.
	InputEdgePx      *Range       `json:"input_edge_px,omitempty"`
	InputPixels      *Range       `json:"input_pixels,omitempty"`
	InputAspectRatio *AspectRange `json:"input_aspect_ratio,omitempty"`
	// InputOutOfRange is what an input image outside those bounds gets: rejected, scaled.
	InputOutOfRange string `json:"input_out_of_range,omitempty"`
	DownscaleAbove  *struct {
		LongEdgePx   *int `json:"long_edge_px,omitempty"`
		VisualTokens *int `json:"visual_tokens,omitempty"`
	} `json:"downscale_above,omitempty"`
	Patches *struct {
		EdgePx          *int   `json:"edge_px,omitempty"`
		TokenMultiplier string `json:"token_multiplier,omitempty"`
		MaxPerImage     *int   `json:"max_per_image,omitempty"`
	} `json:"patches,omitempty"`
	DetailDefault string        `json:"detail_default,omitempty"`
	DetailLevels  []DetailLevel `json:"detail_levels,omitempty"`
	Note          string        `json:"note,omitempty"`
	Sources       []Source      `json:"sources,omitempty"`

	// Outputs are the images the model generates; OutputSizeRule the rule free sizes follow.
	Outputs                  []ImageOutput     `json:"outputs,omitempty"`
	OutputTokens             map[string]int    `json:"output_tokens,omitempty"`
	OutputTokenTable         []ImageTokenEntry `json:"output_token_table,omitempty"`
	OutputTokensRule         *PixelTokenRule   `json:"output_tokens_rule,omitempty"`
	OutputSizeRule           *SizeRule         `json:"output_size_rule,omitempty"`
	PartialImageOutputTokens *int              `json:"partial_image_output_tokens,omitempty"`
	InputTokensPerImage      *int              `json:"input_tokens_per_image,omitempty"`
	// InputTokensRule is how an input image's tokens are counted from its pixels.
	InputTokensRule *PixelTokenRule `json:"input_tokens_rule,omitempty"`
	// AutoSize is what size auto gives.
	AutoSize           *AutoSize `json:"auto_size,omitempty"`
	ReferenceParameter string    `json:"reference_parameter,omitempty"`
	// EditMask and EditMarkup: an edit takes a mask, a markup overlay.
	EditMask   *bool `json:"edit_mask,omitempty"`
	EditMarkup *bool `json:"edit_markup,omitempty"`
	Mask       *struct {
		SameFormatAndSize *bool  `json:"same_format_and_size,omitempty"`
		MaxSize           string `json:"max_size,omitempty"`
		AlphaRequired     *bool  `json:"alpha_required,omitempty"`
		Note              string `json:"note,omitempty"`
	} `json:"mask,omitempty"`
	MaxInputReferences      map[string]int `json:"max_input_references,omitempty"`
	MaxInputAndOutputImages *int           `json:"max_input_and_output_images,omitempty"`
	ThoughtImages           *struct {
		Max    *int  `json:"max,omitempty"`
		Billed *bool `json:"billed,omitempty"`
	} `json:"thought_images,omitempty"`
	MaxPromptCharacters *int     `json:"max_prompt_characters,omitempty"`
	Languages           []string `json:"languages,omitempty"`
	Tiles               *struct {
		EdgePx         *int   `json:"edge_px,omitempty"`
		ShortestSidePx *int   `json:"shortest_side_px,omitempty"`
		TilePx         *int   `json:"tile_px,omitempty"`
		BaseTokens     *int   `json:"base_tokens,omitempty"`
		TileTokens     *int   `json:"tile_tokens,omitempty"`
		Note           string `json:"note,omitempty"`
	} `json:"tiles,omitempty"`
	Markup *struct {
		MaxPixels *int   `json:"max_pixels,omitempty"`
		MaxSize   string `json:"max_size,omitempty"`
		Note      string `json:"note,omitempty"`
	} `json:"markup,omitempty"`
	GIF *struct {
		MaxFrames       *int `json:"max_frames,omitempty"`
		FrameDurationMs *struct {
			Min     *int `json:"min,omitempty"`
			Max     *int `json:"max,omitempty"`
			Default *int `json:"default,omitempty"`
		} `json:"frame_duration_ms,omitempty"`
		MaxFramePixels *int   `json:"max_frame_pixels,omitempty"`
		Note           string `json:"note,omitempty"`
	} `json:"gif,omitempty"`
	// AnimatedInput is how animated input images are read and billed: video, still.
	AnimatedInput string `json:"animated_input,omitempty"`
	// Layers is layer decomposition (task layer_decomposition).
	Layers *struct {
		Max     *int     `json:"max,omitempty"`
		Formats []string `json:"formats,omitempty"`
		// BaseImage: the whole image comes back beside the layers, in the format BaseFormatField sets.
		BaseImage       *bool  `json:"base_image,omitempty"`
		BaseFormatField string `json:"base_format_field,omitempty"`
		// PartialSuccess false: one failed layer fails the request.
		PartialSuccess *bool `json:"partial_success,omitempty"`
		// Fields are what the response gives for each layer.
		Fields []string `json:"fields,omitempty"`
		OCR    *bool    `json:"ocr,omitempty"`
		// OCROutput is what text recognition returns.
		OCROutput *struct {
			Field     string   `json:"field,omitempty"`
			TextKinds []string `json:"text_kinds,omitempty"`
			Fields    []string `json:"fields,omitempty"`
			Styles    []string `json:"styles,omitempty"`
			Note      string   `json:"note,omitempty"`
		} `json:"ocr_output,omitempty"`
		Note string `json:"note,omitempty"`
	} `json:"layers,omitempty"`
	// Transparency says whether outputs have an alpha channel, by task and condition, and what input it takes.
	Transparency []struct {
		Tasks  []string    `json:"tasks,omitempty"`
		When   []Condition `json:"when,omitempty"`
		Output string      `json:"output"` // rgba, rgb, as_input, model_decides
		Input  *struct {
			Count         *Range   `json:"count,omitempty"`
			AlphaRequired *bool    `json:"alpha_required,omitempty"`
			Formats       []string `json:"formats,omitempty"`
			Note          string   `json:"note,omitempty"`
		} `json:"input,omitempty"`
		Note string `json:"note,omitempty"`
	} `json:"transparency,omitempty"`
	// When are limits that hold where their conditions hold (Under).
	When []ImageWhen `json:"when,omitempty"`
}

// AutoSize is what size auto gives: each output keeps its input's size within Pixels, below it Below, above
// it Above.
type AutoSize struct {
	Pixels Range  `json:"pixels"`
	Below  string `json:"below,omitempty"`
	Above  string `json:"above,omitempty"`
	Note   string `json:"note,omitempty"`
}

// ImageWhen sets image limits where its conditions hold.
type ImageWhen struct {
	When             []Condition   `json:"when"`
	InputFormats     []string      `json:"input_formats,omitempty"`
	InputForms       []string      `json:"input_forms,omitempty"`
	InputPixels      *Range        `json:"input_pixels,omitempty"`
	InputEdgePx      *Range        `json:"input_edge_px,omitempty"`
	InputAspectRatio *AspectRange  `json:"input_aspect_ratio,omitempty"`
	MaxInputImages   *int          `json:"max_input_images,omitempty"`
	MaxInputSize     string        `json:"max_input_size,omitempty"`
	Outputs          []ImageOutput `json:"outputs,omitempty"`
	OutputSizeRule   *SizeRule     `json:"output_size_rule,omitempty"`
	AutoSize         *AutoSize     `json:"auto_size,omitempty"`
	Note             string        `json:"note,omitempty"`
}

// Under returns the image block for a request: the When entry with the most conditions among those that hold
// replaces the fields it names.
func (im *Image) Under(a Attrs) Image {
	out := *im
	w, ok := mostSpecific(im.When, a, func(w ImageWhen) []Condition { return w.When })
	if !ok {
		return out
	}
	if w.InputFormats != nil {
		out.InputFormats = w.InputFormats
	}
	if w.InputForms != nil {
		out.InputForms = w.InputForms
	}
	if w.InputPixels != nil {
		out.InputPixels = w.InputPixels
	}
	if w.InputEdgePx != nil {
		out.InputEdgePx = w.InputEdgePx
	}
	if w.InputAspectRatio != nil {
		out.InputAspectRatio = w.InputAspectRatio
	}
	if w.MaxInputImages != nil {
		out.MaxInputImages = w.MaxInputImages
	}
	if w.MaxInputSize != "" {
		out.MaxInputSize = w.MaxInputSize
	}
	if w.Outputs != nil {
		out.Outputs = w.Outputs
	}
	if w.OutputSizeRule != nil {
		out.OutputSizeRule = w.OutputSizeRule
	}
	if w.AutoSize != nil {
		out.AutoSize = w.AutoSize
	}
	return out
}

// DetailLevel is a value of a request's image detail field, with the sizing the source states for it.
type DetailLevel struct {
	Name        string `json:"name"`
	FitWithinPx *struct {
		Width  int `json:"width"`
		Height int `json:"height"`
	} `json:"fit_within_px,omitempty"`
	MaxDimensionPx *int   `json:"max_dimension_px,omitempty"`
	PatchBudget    *int   `json:"patch_budget,omitempty"`
	SizingAs       string `json:"sizing_as,omitempty"`
	FixedTokens    *int   `json:"fixed_tokens,omitempty"`
	Tokens         *Range `json:"tokens,omitempty"`
	Pixels         *Range `json:"pixels,omitempty"`
	// PixelsAs is the pixels scaled to, as the pixel count of a printed WIDTHxHEIGHT.
	PixelsAs *struct {
		Min string `json:"min,omitempty"`
		Max string `json:"max,omitempty"`
	} `json:"pixels_as,omitempty"`
	Note string `json:"note,omitempty"`
}

// ImageTokenEntry is the output tokens per image of one size, quality and resolution.
type ImageTokenEntry struct {
	Size        string `json:"size,omitempty"`
	Quality     string `json:"quality,omitempty"`
	Resolution  string `json:"resolution,omitempty"`
	AspectRatio string `json:"aspect_ratio,omitempty"`
	Tokens      int    `json:"tokens"`
}

// ImageOutput is one output the model can produce: a size, or an aspect ratio and resolution, with the
// formats and the most images one request returns.
type ImageOutput struct {
	Size        string   `json:"size,omitempty"`
	Quality     string   `json:"quality,omitempty"`
	Formats     []string `json:"formats,omitempty"`
	MaxCount    *int     `json:"max_count,omitempty"`
	AspectRatio string   `json:"aspect_ratio,omitempty"`
	Resolution  string   `json:"resolution,omitempty"`
}

// SizeRule is the rule a free WIDTHxHEIGHT output size must follow.
type SizeRule struct {
	MultipleOfPx *int   `json:"multiple_of_px,omitempty"`
	AspectMin    string `json:"aspect_min,omitempty"` // W:H
	AspectMax    string `json:"aspect_max,omitempty"`
	MaxEdgePx    *int   `json:"max_edge_px,omitempty"`
	MinPixels    *int   `json:"min_pixels,omitempty"`
	MaxPixels    *int   `json:"max_pixels,omitempty"`
	// ExperimentalAbove: sizes above this are experimental.
	ExperimentalAbove string `json:"experimental_above,omitempty"`
	MinEdgePx         *int   `json:"min_edge_px,omitempty"`
	Note              string `json:"note,omitempty"`
}

// Video is what a video model makes, and what it reads of input video.
type Video struct {
	OutputModes []VideoMode `json:"output_modes,omitempty"`
	// InteractiveInputs are what a client sends while the video is generated live to steer it: keyboard
	// (key events, movement and camera look alike) and text.
	InteractiveInputs []string `json:"interactive_inputs,omitempty"`
	AutoDuration      *bool    `json:"auto_duration,omitempty"`
	// PromptOptional: a request with an input image or video may leave the prompt out.
	PromptOptional    *bool `json:"prompt_optional,omitempty"`
	SourceVideo       *bool `json:"source_video,omitempty"`
	ImagesAsReference *bool `json:"images_as_reference,omitempty"`
	// FrameImages lists the frames an input image can pin (first_frame, last_frame).
	FrameImages   []string            `json:"frame_images,omitempty"`
	InputRequires map[string][]string `json:"input_requires,omitempty"`
	// MaxInputReferences is the most reference inputs of each kind (image, video, audio).
	MaxInputReferences    map[string]int  `json:"max_input_references,omitempty"`
	OutputTokensPerSecond map[string]int  `json:"output_tokens_per_second,omitempty"`
	OutputTokensRule      *PixelTokenRule `json:"output_tokens_rule,omitempty"`
	// OutputEncodings are the containers and codecs of outputs, each where its conditions hold.
	OutputEncodings []Encoding `json:"output_encodings,omitempty"`
	// LastFrame is the output's last frame, returned as an image on request.
	LastFrame *struct {
		Formats     []string `json:"formats,omitempty"`
		Size        string   `json:"size,omitempty"` // as_output
		Field       string   `json:"field,omitempty"`
		Watermarked *bool    `json:"watermarked,omitempty"`
		Note        string   `json:"note,omitempty"`
	} `json:"last_frame,omitempty"`
	Keyframes *struct {
		Max       *int `json:"max,omitempty"`
		PerSecond *int `json:"per_second,omitempty"`
	} `json:"keyframes,omitempty"`
	GeneratesAudio *bool `json:"generates_audio,omitempty"`
	LipSync        *bool `json:"lip_sync,omitempty"`
	Extension      *struct {
		MaxTotalSeconds string `json:"max_total_seconds,omitempty"`
		LookbackSeconds string `json:"lookback_seconds,omitempty"`
		Note            string `json:"note,omitempty"`
	} `json:"extension,omitempty"`
	MaxInputVideoSeconds map[string]string `json:"max_input_video_seconds,omitempty"`
	InputForms           []string          `json:"input_forms,omitempty"`
	InputFormats         []string          `json:"input_formats,omitempty"`
	MaxInputSize         string            `json:"max_input_size,omitempty"`
	// MaxInputSizes is the largest input video by input form, where they differ.
	MaxInputSizes            map[string]string `json:"max_input_sizes,omitempty"`
	RecommendedMaxResolution string            `json:"recommended_max_resolution,omitempty"`
	// InputFPS, InputFrames and InputTokensPerFrame are how an input video is read.
	InputFPS            *Range `json:"input_fps,omitempty"`
	InputFrames         *Range `json:"input_frames,omitempty"`
	InputTokensPerFrame *Range `json:"input_tokens_per_frame,omitempty"`
	// InputPixelsPerFrame is the pixels a frame is read at; InputTokensPerVideo the tokens a video counts as.
	InputPixelsPerFrame *Range `json:"input_pixels_per_frame,omitempty"`
	InputTokensPerVideo *Range `json:"input_tokens_per_video,omitempty"`
	// FrameResampling is how too many (Above) or too few (Below) sampled frames are resampled.
	FrameResampling *struct {
		Above *FrameCount `json:"above,omitempty"`
		Below *FrameCount `json:"below,omitempty"`
		Note  string      `json:"note,omitempty"`
	} `json:"frame_resampling,omitempty"`
	// FrameTimestamp is the text put before each input frame, as printed.
	FrameTimestamp string `json:"frame_timestamp,omitempty"`
	// AudioTrack is whether an input video's audio is understood, and in which formats.
	AudioTrack *struct {
		Understood bool     `json:"understood"`
		Formats    []string `json:"formats,omitempty"`
		Note       string   `json:"note,omitempty"`
	} `json:"audio_track,omitempty"`
	MaxPromptCharacters *int `json:"max_prompt_characters,omitempty"`
	// Languages are the languages prompts may be written in.
	Languages []string `json:"languages,omitempty"`
	// FaceInput is whether inputs may show real people's faces.
	FaceInput *struct {
		RealFaces  string `json:"real_faces"` // rejected, accepted
		Exceptions []struct {
			Kind   string `json:"kind"` // own_outputs, preset_avatars, authorized_assets
			Within string `json:"within,omitempty"`
			Note   string `json:"note,omitempty"`
		} `json:"exceptions,omitempty"`
		Note string `json:"note,omitempty"`
	} `json:"face_input,omitempty"`
	// InputImage is what an input image (a frame, a reference) must be.
	InputImage *struct {
		Formats     []string     `json:"formats,omitempty"`
		MaxSize     string       `json:"max_size,omitempty"`
		AspectRatio *AspectRange `json:"aspect_ratio,omitempty"`
		EdgePx      *Range       `json:"edge_px,omitempty"`
		FrameRatio  *Range       `json:"frame_ratio,omitempty"`
		Note        string       `json:"note,omitempty"`
	} `json:"input_image,omitempty"`
	// DefaultSizeRule is the output size of a request that sets none, where it follows the input image.
	DefaultSizeRule *struct {
		ShortEdgePx *int   `json:"short_edge_px,omitempty"`
		LongEdge    string `json:"long_edge,omitempty"`
		Note        string `json:"note,omitempty"`
	} `json:"default_size_rule,omitempty"`
	// ReferenceVideo is what reference videos of a generation request must be.
	ReferenceVideo *struct {
		FPS             *Range       `json:"fps,omitempty"`
		Pixels          *Range       `json:"pixels,omitempty"`
		AspectRatio     *AspectRange `json:"aspect_ratio,omitempty"`
		EdgePx          *Range       `json:"edge_px,omitempty"`
		ClipSeconds     *Range       `json:"clip_seconds,omitempty"`
		MaxTotalSeconds string       `json:"max_total_seconds,omitempty"`
		MaxSize         string       `json:"max_size,omitempty"`
		Encodings       []Encoding   `json:"encodings,omitempty"`
		Resolutions     []string     `json:"resolutions,omitempty"`
		Note            string       `json:"note,omitempty"`
		Sources         []Source     `json:"sources,omitempty"`
	} `json:"reference_video,omitempty"`
	// ReferenceAudio is what reference audio of a generation request must be.
	ReferenceAudio *struct {
		ClipSeconds     *Range   `json:"clip_seconds,omitempty"`
		MaxTotalSeconds string   `json:"max_total_seconds,omitempty"`
		Formats         []string `json:"formats,omitempty"`
		MaxSize         string   `json:"max_size,omitempty"`
		InputForms      []string `json:"input_forms,omitempty"`
		Note            string   `json:"note,omitempty"`
		Sources         []Source `json:"sources,omitempty"`
	} `json:"reference_audio,omitempty"`
	Note    string   `json:"note,omitempty"`
	Sources []Source `json:"sources,omitempty"`
}

// Encoding is a container and the codecs in it; When (outputs only) the outputs that take it.
type Encoding struct {
	When          []Condition `json:"when,omitempty"`
	Container     string      `json:"container,omitempty"`
	VideoCodecs   []string    `json:"video_codecs,omitempty"`
	AudioCodecs   []string    `json:"audio_codecs,omitempty"`
	PixelFormat   string      `json:"pixel_format,omitempty"`
	BitDepth      *int        `json:"bit_depth,omitempty"`
	AudioChannels *int        `json:"audio_channels,omitempty"`
	Note          string      `json:"note,omitempty"`
}

// FrameCount is a number of frames and the tokens each counts as there.
type FrameCount struct {
	Frames         int  `json:"frames"`
	TokensPerFrame *int `json:"tokens_per_frame,omitempty"`
}

// VideoMode is one way the model makes video: from an input type (text, image, video, reference), by an
// operation (generate, edit, extend), at a resolution or size, for some durations.
type VideoMode struct {
	InputType     string `json:"input_type"`
	Operation     string `json:"operation,omitempty"`
	Resolution    string `json:"resolution,omitempty"`
	Size          string `json:"size,omitempty"`
	AspectRatio   string `json:"aspect_ratio,omitempty"`
	Seconds       []int  `json:"seconds,omitempty"`
	FPS           []int  `json:"fps,omitempty"`
	SecondsRange  *Range `json:"seconds_range,omitempty"`
	ExtendSeconds *Range `json:"extend_seconds,omitempty"`
	// FollowsInput are what follows the input instead of a value of the mode's own (resolution, size,
	// aspect_ratio, duration); FollowsInputTolerance how far the output may fall Below or go Above the input's,
	// by item (seconds for duration).
	FollowsInput          []string             `json:"follows_input,omitempty"`
	FollowsInputTolerance map[string]Tolerance `json:"follows_input_tolerance,omitempty"`
	UpscaledFrom          string               `json:"upscaled_from,omitempty"`
	MinSourceSeconds      string               `json:"min_source_seconds,omitempty"`
	MaxSourceSeconds      string               `json:"max_source_seconds,omitempty"`
}

// Tolerance is how far a value may fall below or exceed the one it follows; empty: not stated.
type Tolerance struct {
	Below string `json:"below,omitempty"`
	Above string `json:"above,omitempty"`
	Note  string `json:"note,omitempty"`
}

// Parameter is a request field beyond the dialect's own vocabulary, with the values it takes.
type Parameter struct {
	// Name is the field as the dialect spells it (a dotted path for nested fields).
	Name string `json:"name"`
	// Key is the stable name across dialects that spell the field differently; empty: Name.
	Key    string       `json:"key,omitempty"`
	Values []string     `json:"values,omitempty"`
	Min    *json.Number `json:"min,omitempty"`
	Max    *json.Number `json:"max,omitempty"`
	Input  string       `json:"input,omitempty"` // text, json: free input
	// Default applies where no Defaults entry does.
	Default  string `json:"default,omitempty"`
	Defaults []struct {
		When  []Condition `json:"when"`
		Value string      `json:"value"`
		Note  string      `json:"note,omitempty"`
	} `json:"defaults,omitempty"`
	// MinExclusive and MaxExclusive: the bound itself is not taken.
	MinExclusive  bool `json:"min_exclusive,omitempty"`
	MaxExclusive  bool `json:"max_exclusive,omitempty"`
	MaxCharacters *int `json:"max_characters,omitempty"`
	MaxTokens     *int `json:"max_tokens,omitempty"`
	// MaxBytes is the most bytes a free-text value may have.
	MaxBytes *int        `json:"max_bytes,omitempty"`
	When     []Condition `json:"when,omitempty"`
	// In is where the request carries it: body, query, header, text_command (--name value in the prompt);
	// empty: body. Dialect is the dialect of the request that carries it, where not the model's own (ark.files).
	In      string `json:"in,omitempty"`
	Dialect string `json:"dialect,omitempty"`
	// Aliases are other names the request may use for it.
	Aliases []string `json:"aliases,omitempty"`
	// Integer: only whole numbers; Step: values are Min plus a whole multiple of Step.
	Integer bool   `json:"integer,omitempty"`
	Step    string `json:"step,omitempty"`
	// Overrides are request fields this one takes precedence over (they have no effect when both are sent).
	Overrides []string `json:"overrides,omitempty"`
	// ValueMeanings say what single values mean (Means model_decides, random) or stand for (Label).
	ValueMeanings []struct {
		Value string      `json:"value"`
		Means string      `json:"means,omitempty"`
		Label string      `json:"label,omitempty"`
		When  []Condition `json:"when,omitempty"`
		Note  string      `json:"note,omitempty"`
	} `json:"value_meanings,omitempty"`
	// Echoed: the response returns the value sent; OnInvalid what a value it does not take gets (error, ignored).
	Echoed         *bool             `json:"echoed,omitempty"`
	OnInvalid      string            `json:"on_invalid,omitempty"`
	Priced         *bool             `json:"priced,omitempty"`
	Nullable       *bool             `json:"nullable,omitempty"`
	Lifecycle      string            `json:"lifecycle,omitempty"`
	ValueLifecycle map[string]string `json:"value_lifecycle,omitempty"`
	// Forms are exclusive alternatives the value takes (a named tier or WIDTHxHEIGHT): a request sends a value
	// of exactly one of them.
	Forms   []ParameterForm `json:"forms,omitempty"`
	Note    string          `json:"note,omitempty"`
	Source  *Source         `json:"source,omitempty"`
	Sources []Source        `json:"sources,omitempty"`
}

// ParameterForm is one form of a parameter's value: named Values, or WIDTHxHEIGHT within Dimensions, where
// When holds.
type ParameterForm struct {
	Values     []string    `json:"values,omitempty"`
	Dimensions *SizeRule   `json:"dimensions,omitempty"`
	When       []Condition `json:"when,omitempty"`
	Note       string      `json:"note,omitempty"`
}

// ID is the parameter's stable name: Key, else Name.
func (p Parameter) ID() string {
	if p.Key != "" {
		return p.Key
	}
	return p.Name
}

// Parameter finds a request parameter by its stable name (Parameter.ID) or its dialect name: the model's
// (or offer's) own, else one the serving provider takes for every model.
func (m *Model) Parameter(name string) (Parameter, bool) {
	ps := m.Parameters
	if m.Provider != nil {
		ps = append(append([]Parameter(nil), ps...), m.Provider.Parameters...)
	}
	for _, p := range ps {
		if p.ID() == name || p.Name == name {
			return p, true
		}
	}
	return Parameter{}, false
}

// Takes reports whether the parameter takes a value: known is false when the catalog lists neither
// values nor bounds (free input).
func (p Parameter) Takes(v string) (takes, known bool) {
	if len(p.Values) > 0 {
		for _, x := range p.Values {
			if strings.EqualFold(x, v) {
				return true, true
			}
		}
		return false, true
	}
	if p.Min == nil && p.Max == nil {
		return false, false
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return false, true
	}
	if p.Min != nil {
		if lo, err := p.Min.Float64(); err == nil && f < lo {
			return false, true
		}
	}
	if p.Max != nil {
		if hi, err := p.Max.Float64(); err == nil && f > hi {
			return false, true
		}
	}
	return true, true
}

// WithParameterDefaults returns a with the effective value of every request parameter the request leaves
// out: the default the parameter states (its Defaults entry with the most conditions that hold, else
// Default), under parameters.<name> and parameters.<key>, as a string for a parameter with values and a number
// for one with bounds. A parameter the request sets (a has its attribute) keeps the request's value. Price and
// Applying test conditions against these effective values.
func (m *Model) WithParameterDefaults(a Attrs) Attrs {
	ps := m.Parameters
	if m.Provider != nil {
		ps = append(append([]Parameter(nil), ps...), m.Provider.Parameters...)
	}
	return withDefaults(ps, a)
}

func withDefaults(ps []Parameter, a Attrs) Attrs {
	out := a
	copied := false
	for _, p := range ps {
		names := []string{"parameters." + p.Name}
		if p.Key != "" && p.Key != p.Name {
			names = append(names, "parameters."+p.Key)
		}
		set := false
		for _, n := range names {
			_, s := a.Strings[n]
			_, x := a.Numbers[n]
			set = set || s || x
		}
		if set {
			continue
		}
		v := p.Default
		if d, ok := mostSpecific(p.Defaults, a, func(d struct {
			When  []Condition `json:"when"`
			Value string      `json:"value"`
			Note  string      `json:"note,omitempty"`
		}) []Condition {
			return d.When
		}); ok {
			v = d.Value
		}
		if v == "" {
			continue
		}
		if !copied {
			out.Strings, out.Numbers = cloneMap(a.Strings), cloneMap(a.Numbers)
			copied = true
		}
		for _, n := range names {
			if r, ok := ParseNumber(v); ok && len(p.Values) == 0 && (p.Min != nil || p.Max != nil) {
				out.Numbers[n] = r
			} else {
				out.Strings[n] = v
			}
		}
	}
	return out
}

// ParseNumber reads s, a JSON number with an exponent within ±1000, as an exact number attribute
// (Attrs.Numbers): a new big.Rat.
func ParseNumber(s string) (*big.Rat, bool) {
	d, err := neutral.ParseDecimal(s)
	if err != nil {
		return nil, false
	}
	return d.Rat(), true
}

func cloneMap[V any](m map[string]V) map[string]V {
	out := make(map[string]V, len(m)+4)
	for k, v := range m {
		out[k] = v
	}
	return out
}
