package mineru

import (
	"github.com/Bowl42/modelwire/dialect/mistral/ocr"
	"strings"
	"testing"
)

func TestContract(t *testing.T) {
	if _, err := Busy(strings.NewReader(`{"status":"healthy"}`)); err == nil {
		t.Fatal("unpatched")
	}
	if _, err := Submitted(strings.NewReader(`{"task_id":"../health"}`)); err == nil {
		t.Fatal("path")
	}
	in := ocr.Input{Model: "mineru", Data: []byte("%PDF-"), Start: 2, End: 2}
	for _, i := range []string{"2", "1"} {
		b, n, err := Result(strings.NewReader(`{"document_pages":100,"markdown":"","pages":[{"index":`+i+`,"markdown":"","images":[]}]}`), in, 1)
		if i == "1" && err == nil {
			t.Fatal("wrong index")
		}
		if i == "2" && (err != nil || n != 1 || string(b) != `{"model":"mineru","pages":[{"index":2,"markdown":"","images":[],"dimensions":null}],"markdown":"","document_pages":100,"usage_info":{"pages_processed":1,"doc_size_bytes":5}}`) {
			t.Fatal(string(b), err)
		}
	}
}
