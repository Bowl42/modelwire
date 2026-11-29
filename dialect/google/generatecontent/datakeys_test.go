package generatecontent

import "testing"

// callKey names functionCall in dataKeys, and the union fits the bits the scan keeps it in.
func TestCallKey(t *testing.T) {
	if dataKeys[callKey] != "functionCall" || len(dataKeys) > 16 {
		t.Fatalf("dataKeys %v, callKey %d", dataKeys, callKey)
	}
}
