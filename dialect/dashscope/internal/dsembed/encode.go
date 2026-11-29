package dsembed

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// AppendItems appends the array of output.embeddings for the records vs: records of one input that follow
// each other make one item (a dense and a sparse vector of one text), each item naming its position as
// index says (Index or TextIndex), then its vectors in record order, then its type (typeOf: "" for none),
// then the members its records keep in Extra under origin, in name order. A record of a type the wire
// does not carry (other than float and, with sparse, sparse) is an error.
func AppendItems(dst []byte, origin string, vs []neutral.Vector, index string, sparse bool, typeOf func(v *neutral.Vector) string) ([]byte, error) {
	dst = append(dst, '[')
	for i := 0; i < len(vs); {
		j := i + 1
		for j < len(vs) && vs[j].Input == vs[i].Input && vs[j].Type != vs[i].Type && j-i < 2 {
			j++
		}
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = append(dst, '{', '"')
		dst = append(dst, index...)
		dst = append(dst, '"', ':')
		dst = strconv.AppendInt(dst, int64(vs[i].Input), 10)
		var keys []string
		for k := i; k < j; k++ {
			v := &vs[k]
			switch {
			case v.Type == neutral.VectorFloat:
				dst = append(dst, `,"embedding":`...)
				var err error
				if dst, err = AppendFloats(dst, v.Float); err != nil {
					return nil, fmt.Errorf("%s: vectors[%d]: %w", origin, k, err)
				}
			case v.Type == neutral.VectorSparse && sparse:
				dst = append(dst, `,"sparse_embedding":[`...)
				for n, x := range v.Sparse {
					if n > 0 {
						dst = append(dst, ',')
					}
					dst = append(dst, `{"index":`...)
					dst = strconv.AppendInt(dst, int64(x.Index), 10)
					dst = append(dst, `,"value":`...)
					var err error
					if dst, err = appendFloat(dst, x.Value); err != nil {
						return nil, fmt.Errorf("%s: vectors[%d]: %w", origin, k, err)
					}
					if x.Token != "" {
						dst = append(dst, `,"token":`...)
						dst = wire.AppendJSONString(dst, []byte(x.Token))
					}
					dst = append(dst, '}')
				}
				dst = append(dst, ']')
			default:
				return nil, fmt.Errorf("%s: vectors[%d]: the API carries no %s vectors", origin, k, v.Type)
			}
			for key := range v.Extra.Of(origin) {
				if key != "type" && !slices.Contains(keys, key) {
					keys = append(keys, key)
				}
			}
		}
		if typeOf != nil {
			if t := typeOf(&vs[i]); t != "" {
				dst = append(dst, `,"type":`...)
				dst = wire.AppendJSONString(dst, []byte(t))
			}
		}
		slices.Sort(keys)
		for _, key := range keys {
			for k := i; k < j; k++ {
				if raw, ok := vs[k].Extra.Of(origin)[key]; ok {
					dst = append(dst, ',')
					dst = wire.AppendJSONString(dst, []byte(key))
					dst = append(dst, ':')
					dst = append(dst, raw...)
					break
				}
			}
		}
		dst = append(dst, '}')
		i = j
	}
	return append(dst, ']'), nil
}

// AppendFloats appends a JSON array of the values, each in the shortest form that reads back as the same
// float32.
func AppendFloats(dst []byte, fs []float32) ([]byte, error) {
	dst = append(dst, '[')
	for i, f := range fs {
		if i > 0 {
			dst = append(dst, ',')
		}
		var err error
		if dst, err = appendFloat(dst, f); err != nil {
			return nil, err
		}
	}
	return append(dst, ']'), nil
}

func appendFloat(dst []byte, f float32) ([]byte, error) {
	if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
		return nil, fmt.Errorf("%v is not a JSON number", f)
	}
	return strconv.AppendFloat(dst, float64(f), 'g', -1, 32), nil
}

// Unique checks that the JSON object b names no member twice, nor do the objects at its members named
// nested (input, parameters): a body naming one twice is read otherwise by different JSON decoders (the
// first or the last wins), so it is refused, as a body naming model twice is.
func Unique(origin string, b []byte, nested ...string) error {
	if err := unique(b); err != nil {
		return fmt.Errorf("%s request: %w", origin, err)
	}
	for _, n := range nested {
		if v, ok := jsonscan.Find(b, n); ok && len(bytes.TrimSpace(v)) > 0 && bytes.TrimSpace(v)[0] == '{' {
			if err := unique(v); err != nil {
				return fmt.Errorf("%s request: %s: %w", origin, n, err)
			}
		}
	}
	return nil
}

func unique(b []byte) error {
	var seen []string
	it := jsonscan.Open(b)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		name := m.Name()
		if slices.Contains(seen, name) {
			return fmt.Errorf("%s named twice", name)
		}
		seen = append(seen, name)
	}
	return it.Err()
}
