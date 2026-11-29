package neutral

// CountTokensRequest counts the input of a chat request (system, messages, tools) as the model would
// read it, without running the model.
type CountTokensRequest struct {
	Model string `json:"model,omitempty"`
	// Request is the chat request whose input is counted.
	Request *Request `json:"request"`
	User    string   `json:"user,omitempty"`
	Extra   Extra    `json:"extra,omitempty"`
}

// CountTokensResponse is the count of a request's input.
type CountTokensResponse struct {
	Model string `json:"model,omitempty"`
	// Created is the Unix time the API answered, when it says.
	Created int64 `json:"created,omitempty"`
	// Count is nil when the answer carries none.
	Count  *TokenCount `json:"count,omitempty"`
	Origin string      `json:"origin,omitempty"`
	Extra  Extra       `json:"extra,omitempty"`
}

// TokenCount is the tokens of a request's input.
type TokenCount struct {
	Tokens int `json:"tokens"`
	// ByModality splits Tokens by modality (text, image, video), when the API does.
	ByModality map[string]int `json:"by_modality,omitempty"`
	Extra      Extra          `json:"extra,omitempty"`
}
