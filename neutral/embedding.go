package neutral

import "encoding/json"

// Embeddings: inputs in, vector records out. One input gives zero or more records: one per vector type it
// is asked in, per modality or segment where the API embeds those apart, none where it failed.

// VectorType is the element type of a vector record.
type VectorType string

const (
	// VectorFloat is float32 values.
	VectorFloat VectorType = "float"
	VectorInt8  VectorType = "int8"
	VectorUint8 VectorType = "uint8"
	// VectorBinary is packed bits, 8 dimensions per byte, the signed-byte convention.
	VectorBinary VectorType = "binary"
	// VectorUbinary is packed bits, the unsigned-byte convention.
	VectorUbinary VectorType = "ubinary"
	VectorSparse  VectorType = "sparse"
)

// Packing is how vectors are written on the wire: JSON numbers or base64 of their bytes. It is a
// representation, not a value: a gateway's response encoder writes the packing its caller asked for,
// whatever the upstream sent.
type Packing string

const (
	PackJSON   Packing = "json"
	PackBase64 Packing = "base64"
)

// EmbeddingRequest asks for embeddings of inputs.
type EmbeddingRequest struct {
	Model string `json:"model,omitempty"`
	// Inputs: each input is embedded as one unit; an input of several parts is one fused unit.
	Inputs     []EmbeddingInput `json:"inputs"`
	Dimensions *int             `json:"dimensions,omitempty"`
	// Types are the vector types asked for; empty: float.
	Types []VectorType `json:"types,omitempty"`
	// Purpose is a registry embedding_purposes word (query, document, similarity, ...).
	Purpose      string `json:"purpose,omitempty"`
	Instructions string `json:"instructions,omitempty"`
	// Truncate is none, start, end or auto: what the API does with an input over its length.
	Truncate  string  `json:"truncate,omitempty"`
	Normalize *bool   `json:"normalize,omitempty"`
	Packing   Packing `json:"packing,omitempty"`
	// Output is the storage location an asynchronous job writes to, where the caller chooses it.
	Output   *Media `json:"output,omitempty"`
	Deferred bool   `json:"deferred,omitempty"`
	User     string `json:"user,omitempty"`
	Extra    Extra  `json:"extra,omitempty"`
}

// EmbeddingInput is one input: parts (text, image, audio, video, document; several parts are one fused
// input), or token ids.
type EmbeddingInput struct {
	Parts  []Part `json:"parts,omitempty"`
	Tokens []int  `json:"tokens,omitempty"`
	Title  string `json:"title,omitempty"`
	Extra  Extra  `json:"extra,omitempty"`
}

// Vector is one vector record: one vector of one type for one input (or one modality or one segment of
// it). Exactly the payload field its Type names is set.
type Vector struct {
	// Input is the index of the input it embeds, in the request as the caller made it (after Merge, the
	// original request's index).
	Input int        `json:"input"`
	Type  VectorType `json:"type"`
	// Dimensions is the vector's length (for packed bits, the number of bits; the byte length is
	// ceil(Dimensions/8)). Sparse vectors: the vocabulary size where the API states it, else 0.
	Dimensions int `json:"dimensions"`

	Float  []float32     `json:"float,omitempty"`
	Int8   []int8        `json:"int8,omitempty"`
	Uint8  []uint8       `json:"uint8,omitempty"`
	Bits   []byte        `json:"bits,omitempty"` // binary and ubinary: packed, as the API's bytes
	Sparse []SparseValue `json:"sparse,omitempty"`

	// Modality is what the vector embeds where the API says (text, image, video, audio, fusion).
	Modality string `json:"modality,omitempty"`
	// Span locates a segment's vector in its input.
	Span      *EmbeddingSpan `json:"span,omitempty"`
	Truncated *bool          `json:"truncated,omitempty"`
	Extra     Extra          `json:"extra,omitempty"`
}

// Clone is an owned copy of v: its payload and span copied, so that it stays valid after the iterator
// that yielded v moves on.
func (v *Vector) Clone() Vector {
	c := *v
	if v.Float != nil {
		c.Float = append(make([]float32, 0, len(v.Float)), v.Float...)
	}
	if v.Int8 != nil {
		c.Int8 = append(make([]int8, 0, len(v.Int8)), v.Int8...)
	}
	if v.Uint8 != nil {
		c.Uint8 = append(make([]uint8, 0, len(v.Uint8)), v.Uint8...)
	}
	if v.Bits != nil {
		c.Bits = append(make([]byte, 0, len(v.Bits)), v.Bits...)
	}
	if v.Sparse != nil {
		c.Sparse = append(make([]SparseValue, 0, len(v.Sparse)), v.Sparse...)
	}
	if v.Span != nil {
		s := *v.Span
		c.Span = &s
	}
	if v.Truncated != nil {
		t := *v.Truncated
		c.Truncated = &t
	}
	c.Extra = cloneExtra(v.Extra)
	return c
}

func cloneExtra(e Extra) Extra {
	if e == nil {
		return nil
	}
	out := make(Extra, len(e))
	for d, fs := range e {
		m := make(map[string]json.RawMessage, len(fs))
		for k, v := range fs {
			m[k] = append(json.RawMessage(nil), v...)
		}
		out[d] = m
	}
	return out
}

// SparseValue is one non-zero value of a sparse vector.
type SparseValue struct {
	Index int     `json:"index"`
	Value float32 `json:"value"`
	Token string  `json:"token,omitempty"`
}

// EmbeddingSpan locates a segment's vector in its input.
type EmbeddingSpan struct {
	StartSeconds *float64 `json:"start_seconds,omitempty"`
	EndSeconds   *float64 `json:"end_seconds,omitempty"`
	StartChar    *int     `json:"start_char,omitempty"`
	EndChar      *int     `json:"end_char,omitempty"`
}

// InputFailure is an input the answer embeds nothing for, and why (a failed segment of a segmented job,
// a failed request of a split).
type InputFailure struct {
	Input int    `json:"input"`
	Error *Error `json:"error"`
}

// EmbeddingResponse is the vector records of a request, or the job making them.
type EmbeddingResponse struct {
	Model string `json:"model,omitempty"`
	// Vectors are the records, in the order the API gave them (for each input, its records in order).
	Vectors  []Vector       `json:"vectors"`
	Failures []InputFailure `json:"failures,omitempty"`
	Packing  Packing        `json:"packing,omitempty"`
	Job      *Job           `json:"job,omitempty"`
	// Result is a file holding the records, where the API answers with one (an asynchronous job's result
	// URL), as TranscriptionResponse.Result is for a transcript.
	Result *Media `json:"result,omitempty"`
	// Usage is the call's usage; for an answer merged from several calls (EmbeddingPlan.Merge), their
	// Sum, whose Calls counts them.
	Usage *Usage `json:"usage,omitempty"`
	// Parts is the usage of each call a merged answer was made of, as each reported it (nil where that
	// call reported none), in plan order: what pricing reads per call. Nil for the answer to one request.
	Parts  []*Usage `json:"parts,omitempty"`
	Origin string   `json:"origin,omitempty"`
	Extra  Extra    `json:"extra,omitempty"`
}
