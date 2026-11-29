package embeddings

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"runtime"
	"slices"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Benchmarks of reading the largest OpenAI embeddings answer (2048 inputs of 3072 dimensions, base64:
// 32 MB) record by record, against the whole-body ways: DecodeResponse of the body read whole, and
// encoding/json into []neutral.Vector. Run interleaved, alternating the order of the cases between rounds
// (EMBED_BENCH_REVERSE=1 reverses it), and compare with benchstat.

const (
	benchInputs = 2048
	benchDims   = 3072
)

var benchBody = once(func() []byte { return base64Body(benchInputs, benchDims) })

func once(f func() []byte) func() []byte {
	var b []byte
	return func() []byte {
		if b == nil {
			b = f()
		}
		return b
	}
}

// oldWay reads a body whole and decodes it with encoding/json into owned vectors.
func oldWay(r io.Reader) ([]neutral.Vector, error) {
	body, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	var x struct {
		Data []struct {
			Index     int             `json:"index"`
			Embedding json.RawMessage `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &x); err != nil {
		return nil, err
	}
	out := make([]neutral.Vector, len(x.Data))
	for i, d := range x.Data {
		var s string
		if err := json.Unmarshal(d.Embedding, &s); err != nil {
			return nil, err
		}
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, err
		}
		f := make([]float32, len(raw)/4)
		copy(f, wire.LittleEndianFloats(raw))
		out[i] = neutral.Vector{Input: d.Index, Type: neutral.VectorFloat, Dimensions: len(f), Float: f}
	}
	return out, nil
}

type benchCase struct {
	name string
	run  func(b *testing.B, body []byte)
}

func cases(cs []benchCase) []benchCase {
	if os.Getenv("EMBED_BENCH_REVERSE") != "" {
		slices.Reverse(cs)
	}
	return cs
}

func BenchmarkEmbeddings(b *testing.B) {
	body := benchBody()
	for _, c := range cases([]benchCase{
		{"records", func(b *testing.B, body []byte) {
			var sum float32
			for b.Loop() {
				r := codec{}.NewEmbeddingBodyReader(bytes.NewReader(body), wire.BodyLimits{})
				for {
					v, err := r.Next()
					if err == io.EOF {
						break
					}
					if err != nil {
						b.Fatal(err)
					}
					sum += v.Float[0]
				}
				if _, err := r.Response(); err != nil {
					b.Fatal(err)
				}
			}
			_ = sum
		}},
		{"decode_response", func(b *testing.B, body []byte) {
			for b.Loop() {
				whole, err := io.ReadAll(bytes.NewReader(body))
				if err != nil {
					b.Fatal(err)
				}
				if _, err := (codec{}).DecodeResponse(wire.JSONResponse(whole)); err != nil {
					b.Fatal(err)
				}
			}
		}},
		{"encoding_json", func(b *testing.B, body []byte) {
			for b.Loop() {
				if _, err := oldWay(bytes.NewReader(body)); err != nil {
					b.Fatal(err)
				}
			}
		}},
	}) {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			var m0, m1 runtime.MemStats
			runtime.ReadMemStats(&m0)
			c.run(b, body)
			runtime.ReadMemStats(&m1)
			b.ReportMetric(float64(m1.Mallocs-m0.Mallocs)/float64(b.N)/benchInputs, "allocs/record")
		})
	}
}

// peakDuring reads a body with read, sampling the live heap (after a GC) every every records, and returns
// the largest growth over what was live before.
func peakDuring(t testing.TB, every int, read func(each func())) int64 {
	var before, now runtime.MemStats
	// a body read before, so that what the process keeps across bodies (encoding/json's pools) is there
	warm := codec{}.NewEmbeddingBodyReader(bytes.NewReader(base64Body(2, 4)), wire.BodyLimits{})
	for {
		if _, err := warm.Next(); err != nil {
			break
		}
	}
	// twice: the first moves pooled objects to the victim cache, the second frees them
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&before)
	var peak int64
	n := 0
	read(func() {
		if n++; n%every != 0 {
			return
		}
		runtime.GC()
		runtime.ReadMemStats(&now)
		peak = max(peak, int64(now.HeapAlloc)-int64(before.HeapAlloc))
	})
	runtime.GC()
	runtime.ReadMemStats(&now)
	return max(peak, int64(now.HeapAlloc)-int64(before.HeapAlloc))
}

// The design's budget for ReadEmbeddings: what it holds at once is one record and a 64 KB buffer. The
// body is a bytes.Reader over a body made before the measure (the network's bytes are not the reader's).
func TestMemoryBudget(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector allocates")
	}
	// slack is the reader's own state (its structs, a member name, the members kept: under 1 KB)
	const slack = 1 << 10
	// one P, so that the GC starts no thread of its own while it measures
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	if testing.Short() {
		t.Skip("reads a 32 MB body")
	}
	body := benchBody()
	record := int64(4 * benchDims)
	budget := record + 64<<10
	var held int
	peak := peakDuring(t, 64, func(each func()) {
		r := codec{}.NewEmbeddingBodyReader(bytes.NewReader(body), wire.BodyLimits{})
		for {
			v, err := r.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			held = len(v.Float)
			each()
		}
		runtime.KeepAlive(r)
	})
	if peak > budget+slack {
		t.Errorf("records: peak live %d bytes; budget %d (one record of %d + 64 KB)", peak, budget, record)
	}
	t.Logf("records of %d values: peak live %d bytes over %d records; budget %d (one record of %d + 64 KB)", held, peak, benchInputs, budget, record)
	old := peakDuring(t, 1, func(each func()) {
		vs, err := oldWay(bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		each()
		runtime.KeepAlive(vs)
	})
	t.Logf("encoding/json: peak live %d bytes after the decode (vectors only; the body read whole is freed by then)", old)
}
