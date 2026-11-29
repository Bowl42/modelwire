package catalog

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// A JSON Schema validator for the keywords schema/*.schema.json use (draft 2020-12), with the semantics
// tools/validate.mjs gets from Ajv: patterns are ECMAScript regular expressions with the u flag, lengths count
// code points, numbers compare as IEEE doubles (1 and 1.0 are the same value), date-time is ajv-formats'
// full date-time. A keyword the validator does not implement fails compilation, so a schema change that
// needs one cannot pass unnoticed (Ajv's strict mode refuses unknown keywords alike).

// schemas are the catalog's schemas compiled, by file name.
type schemas struct {
	docs  map[string]map[string]any // the raw documents, by file name
	nodes map[string]*schemaNode    // compiled nodes by "<file>#<pointer>"
}

// compileSchemas compiles every *.schema.json in fsys.
func compileSchemas(fsys fs.FS) (*schemas, error) {
	names, err := fs.Glob(fsys, "*.schema.json")
	if err != nil {
		return nil, err
	}
	s := &schemas{docs: map[string]map[string]any{}, nodes: map[string]*schemaNode{}}
	for _, n := range names {
		b, err := fs.ReadFile(fsys, n)
		if err != nil {
			return nil, err
		}
		v, err := parseValue(b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		d, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: not an object", n)
		}
		s.docs[n] = d
	}
	for _, n := range names {
		if _, err := s.node(n, ""); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// node compiles the schema at a JSON pointer of a document, once.
func (s *schemas) node(file, pointer string) (*schemaNode, error) {
	key := file + "#" + pointer
	if n, ok := s.nodes[key]; ok {
		return n, nil
	}
	doc, ok := s.docs[file]
	if !ok {
		return nil, fmt.Errorf("no schema %s", file)
	}
	var x any = doc
	for _, part := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		if part == "" {
			continue
		}
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		switch y := x.(type) {
		case map[string]any:
			x, ok = y[part]
		case []any:
			i, err := strconv.Atoi(part)
			if ok = err == nil && i >= 0 && i < len(y); ok {
				x = y[i]
			}
		default:
			ok = false
		}
		if !ok {
			return nil, fmt.Errorf("%s: no schema at %s", file, pointer)
		}
	}
	n := &schemaNode{}
	s.nodes[key] = n // before its parts: a schema may refer to itself
	if err := s.compile(n, file, pointer, x); err != nil {
		return nil, err
	}
	return n, nil
}

func (s *schemas) sub(file, pointer string, parts ...string) (*schemaNode, error) {
	for _, p := range parts {
		pointer += "/" + strings.ReplaceAll(strings.ReplaceAll(p, "~", "~0"), "/", "~1")
	}
	return s.node(file, pointer)
}

// schemaNode is one compiled schema.
type schemaNode struct {
	boolean           *bool // a boolean schema
	ref               *schemaNode
	types             []string
	required          []string
	props             map[string]*schemaNode
	patternProps      []patternSchema
	additional        *schemaNode
	items             *schemaNode
	contains          *schemaNode
	minItems          int
	maxItems          int
	minProps          int
	maxProps          int
	minLength         int
	maxLength         int
	uniqueItems       bool
	pattern           *ecmaPattern
	enum              []any
	hasConst          bool
	constant          any
	not               *schemaNode
	propertyNames     *schemaNode
	anyOf, oneOf      []*schemaNode
	allOf             []*schemaNode
	ifS, thenS, elseS *schemaNode
	dependentRequired map[string][]string
	dependentSchemas  map[string]*schemaNode
	minimum, maximum  *float64
	format            string
}

type patternSchema struct {
	pattern *ecmaPattern
	schema  *schemaNode
}

// keywords the validator ignores: annotations and structure.
var annotationKeywords = map[string]bool{"$schema": true, "$id": true, "$defs": true, "title": true,
	"description": true, "default": true, "examples": true, "$comment": true}

func (s *schemas) compile(n *schemaNode, file, pointer string, x any) error {
	if b, ok := x.(bool); ok {
		n.boolean = &b
		return nil
	}
	m, ok := x.(map[string]any)
	if !ok {
		return fmt.Errorf("%s#%s: a schema is an object or a boolean", file, pointer)
	}
	n.minItems, n.maxItems, n.minProps, n.maxProps, n.minLength, n.maxLength = -1, -1, -1, -1, -1, -1
	bad := func(k string) error { return fmt.Errorf("%s#%s: bad %s", file, pointer, k) }
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := m[k]
		var err error
		switch k {
		case "$ref":
			r, _ := v.(string)
			f, frag, _ := strings.Cut(r, "#")
			if f == "" {
				f = file
			}
			n.ref, err = s.node(f, frag)
		case "type":
			switch t := v.(type) {
			case string:
				n.types = []string{t}
			case []any:
				for _, x := range t {
					n.types = append(n.types, x.(string))
				}
			default:
				return bad(k)
			}
		case "required":
			for _, x := range v.([]any) {
				n.required = append(n.required, x.(string))
			}
		case "properties":
			n.props = map[string]*schemaNode{}
			for p := range v.(map[string]any) {
				if n.props[p], err = s.sub(file, pointer, k, p); err != nil {
					return err
				}
			}
		case "patternProperties":
			for p := range v.(map[string]any) {
				re, err := compileECMA(p)
				if err != nil {
					return fmt.Errorf("%s#%s: %w", file, pointer, err)
				}
				sn, err := s.sub(file, pointer, k, p)
				if err != nil {
					return err
				}
				n.patternProps = append(n.patternProps, patternSchema{re, sn})
			}
		case "additionalProperties":
			n.additional, err = s.sub(file, pointer, k)
		case "items":
			n.items, err = s.sub(file, pointer, k)
		case "contains":
			n.contains, err = s.sub(file, pointer, k)
		case "not":
			n.not, err = s.sub(file, pointer, k)
		case "propertyNames":
			n.propertyNames, err = s.sub(file, pointer, k)
		case "if":
			n.ifS, err = s.sub(file, pointer, k)
		case "then":
			n.thenS, err = s.sub(file, pointer, k)
		case "else":
			n.elseS, err = s.sub(file, pointer, k)
		case "anyOf", "oneOf", "allOf":
			var list []*schemaNode
			for i := range v.([]any) {
				sn, err := s.sub(file, pointer, k, strconv.Itoa(i))
				if err != nil {
					return err
				}
				list = append(list, sn)
			}
			switch k {
			case "anyOf":
				n.anyOf = list
			case "oneOf":
				n.oneOf = list
			default:
				n.allOf = list
			}
		case "minItems", "maxItems", "minProperties", "maxProperties", "minLength", "maxLength":
			num, ok := v.(json.Number)
			i, e := strconv.Atoi(string(num))
			if !ok || e != nil || i < 0 {
				return bad(k)
			}
			*map[string]*int{"minItems": &n.minItems, "maxItems": &n.maxItems, "minProperties": &n.minProps, "maxProperties": &n.maxProps,
				"minLength": &n.minLength, "maxLength": &n.maxLength}[k] = i
		case "minimum", "maximum":
			num, ok := v.(json.Number)
			f, e := strconv.ParseFloat(string(num), 64)
			if !ok || e != nil {
				return bad(k)
			}
			if k == "minimum" {
				n.minimum = &f
			} else {
				n.maximum = &f
			}
		case "uniqueItems":
			n.uniqueItems, _ = v.(bool)
		case "pattern":
			p, _ := v.(string)
			if n.pattern, err = compileECMA(p); err != nil {
				return fmt.Errorf("%s#%s: %w", file, pointer, err)
			}
		case "enum":
			n.enum = v.([]any)
		case "const":
			n.hasConst, n.constant = true, v
		case "dependentRequired":
			n.dependentRequired = map[string][]string{}
			for p, req := range v.(map[string]any) {
				for _, x := range req.([]any) {
					n.dependentRequired[p] = append(n.dependentRequired[p], x.(string))
				}
			}
		case "dependentSchemas":
			n.dependentSchemas = map[string]*schemaNode{}
			for p := range v.(map[string]any) {
				if n.dependentSchemas[p], err = s.sub(file, pointer, k, p); err != nil {
					return err
				}
			}
		case "format":
			n.format, _ = v.(string)
			if n.format != "date-time" {
				return fmt.Errorf("%s#%s: format %s is not implemented", file, pointer, n.format)
			}
		default:
			if !annotationKeywords[k] {
				return fmt.Errorf("%s#%s: keyword %s is not implemented", file, pointer, k)
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// instancePath is where a value is in its document, built only when a problem is reported.
type instancePath struct {
	parent *instancePath
	key    string
	index  int // -1 for a member
}

func (p *instancePath) String() string {
	if p == nil {
		return ""
	}
	if p.index >= 0 {
		return p.parent.String() + "/" + strconv.Itoa(p.index)
	}
	return p.parent.String() + "/" + p.key
}

// schemaRun collects the problems of one document; with report nil it stops at the first.
type schemaRun struct {
	report func(path *instancePath, msg string)
}

func (r *schemaRun) fail(path *instancePath, format string, args ...any) {
	if r.report != nil {
		r.report(path, fmt.Sprintf(format, args...))
	}
}

// at is the path of a member (index -1) or an element; nil in a run that does not report.
func (r *schemaRun) at(parent *instancePath, key string, index int) *instancePath {
	if r.report == nil {
		return nil
	}
	return &instancePath{parent, key, index}
}

// quiet is a run that only answers whether a value is valid (anyOf, oneOf, not, if).
var quiet = &schemaRun{}

// valid validates v; it returns whether v is valid, reporting every problem when the run reports.
func (n *schemaNode) valid(r *schemaRun, v any, path *instancePath) bool {
	if n.boolean != nil {
		if !*n.boolean {
			r.fail(path, "is not allowed")
		}
		return *n.boolean
	}
	ok := true
	fail := func(format string, args ...any) bool {
		ok = false
		r.fail(path, format, args...)
		return r.report != nil
	}
	if n.ref != nil && !n.ref.valid(r, v, path) {
		if ok = false; r.report == nil {
			return false
		}
	}
	if len(n.types) > 0 && !typeIn(v, n.types) {
		if !fail("must be %s", strings.Join(n.types, ",")) {
			return false
		}
		return false // nothing else applies to a value of another type
	}
	if n.enum != nil {
		in := false
		for _, e := range n.enum {
			if jsonEqual(v, e) {
				in = true
				break
			}
		}
		if !in && !fail("must be equal to one of the allowed values") {
			return false
		}
	}
	if n.hasConst && !jsonEqual(v, n.constant) && !fail("must be equal to constant") {
		return false
	}
	switch x := v.(type) {
	case map[string]any:
		if !n.object(r, x, path) {
			if ok = false; r.report == nil {
				return false
			}
		}
	case []any:
		if n.minItems >= 0 && len(x) < n.minItems && !fail("must NOT have fewer than %d items", n.minItems) {
			return false
		}
		if n.maxItems >= 0 && len(x) > n.maxItems && !fail("must NOT have more than %d items", n.maxItems) {
			return false
		}
		if n.items != nil {
			for i, e := range x {
				if !n.items.valid(r, e, r.at(path, "", i)) {
					if ok = false; r.report == nil {
						return false
					}
				}
			}
		}
		if n.uniqueItems {
		dup:
			for i := 1; i < len(x); i++ {
				for j := 0; j < i; j++ {
					if jsonEqual(x[i], x[j]) {
						if !fail("must NOT have duplicate items (items ## %d and %d are identical)", j, i) {
							return false
						}
						break dup
					}
				}
			}
		}
		if n.contains != nil {
			found := false
			for _, e := range x {
				if n.contains.valid(quiet, e, nil) {
					found = true
					break
				}
			}
			if !found && !fail("must contain at least 1 valid item") {
				return false
			}
		}
	case string:
		if n.minLength >= 0 || n.maxLength >= 0 {
			l := utf8.RuneCountInString(x)
			if n.minLength >= 0 && l < n.minLength && !fail("must NOT have fewer than %d characters", n.minLength) {
				return false
			}
			if n.maxLength >= 0 && l > n.maxLength && !fail("must NOT have more than %d characters", n.maxLength) {
				return false
			}
		}
		if n.pattern != nil && !n.pattern.match(x) && !fail("must match pattern %q", n.pattern.source) {
			return false
		}
		if n.format == "date-time" && !dateTime(x) && !fail(`must match format "date-time"`) {
			return false
		}
	case json.Number:
		f, _ := strconv.ParseFloat(string(x), 64)
		if n.minimum != nil && f < *n.minimum && !fail("must be >= %v", *n.minimum) {
			return false
		}
		if n.maximum != nil && f > *n.maximum && !fail("must be <= %v", *n.maximum) {
			return false
		}
	}
	if n.not != nil && n.not.valid(quiet, v, nil) && !fail("must NOT be valid") {
		return false
	}
	if n.anyOf != nil {
		matched := false
		for _, s := range n.anyOf {
			if s.valid(quiet, v, nil) {
				matched = true
				break
			}
		}
		if !matched && !fail("must match a schema in anyOf") {
			return false
		}
	}
	if n.oneOf != nil {
		count := 0
		for _, s := range n.oneOf {
			if s.valid(quiet, v, nil) {
				count++
			}
		}
		if count != 1 && !fail("must match exactly one schema in oneOf (matches %d)", count) {
			return false
		}
	}
	for _, s := range n.allOf {
		if !s.valid(r, v, path) {
			if ok = false; r.report == nil {
				return false
			}
		}
	}
	if n.ifS != nil {
		next := n.elseS
		if n.ifS.valid(quiet, v, nil) {
			next = n.thenS
		}
		if next != nil && !next.valid(r, v, path) {
			if ok = false; r.report == nil {
				return false
			}
		}
	}
	return ok
}

func (n *schemaNode) object(r *schemaRun, x map[string]any, path *instancePath) bool {
	ok := true
	fail := func(format string, args ...any) bool {
		ok = false
		r.fail(path, format, args...)
		return r.report != nil
	}
	for _, k := range n.required {
		if _, has := x[k]; !has && !fail("must have required property '%s'", k) {
			return false
		}
	}
	if n.minProps >= 0 && len(x) < n.minProps && !fail("must NOT have fewer than %d properties", n.minProps) {
		return false
	}
	if n.maxProps >= 0 && len(x) > n.maxProps && !fail("must NOT have more than %d properties", n.maxProps) {
		return false
	}
	for k, deps := range n.dependentRequired {
		if _, has := x[k]; has {
			for _, d := range deps {
				if _, has := x[d]; !has && !fail("must have property %s when property %s is present", d, k) {
					return false
				}
			}
		}
	}
	for k, s := range n.dependentSchemas {
		if _, has := x[k]; has && !s.valid(r, x, path) {
			if ok = false; r.report == nil {
				return false
			}
		}
	}
	if n.props == nil && n.patternProps == nil && n.additional == nil && n.propertyNames == nil {
		return ok
	}
	for k, v := range x {
		if n.propertyNames != nil && !n.propertyNames.valid(quiet, k, nil) && !fail("property name '%s' is invalid", k) {
			return false
		}
		known := false
		if s, has := n.props[k]; has {
			known = true
			if !s.valid(r, v, r.at(path, k, -1)) {
				if ok = false; r.report == nil {
					return false
				}
			}
		}
		for _, pp := range n.patternProps {
			if pp.pattern.match(k) {
				known = true
				if !pp.schema.valid(r, v, r.at(path, k, -1)) {
					if ok = false; r.report == nil {
						return false
					}
				}
			}
		}
		if !known && n.additional != nil {
			if n.additional.boolean != nil && !*n.additional.boolean {
				if !fail("must NOT have additional properties (%s)", k) {
					return false
				}
			} else if !n.additional.valid(r, v, r.at(path, k, -1)) {
				if ok = false; r.report == nil {
					return false
				}
			}
		}
	}
	return ok
}

func typeIn(v any, types []string) bool {
	for _, t := range types {
		switch t {
		case "object":
			if _, ok := v.(map[string]any); ok {
				return true
			}
		case "array":
			if _, ok := v.([]any); ok {
				return true
			}
		case "string":
			if _, ok := v.(string); ok {
				return true
			}
		case "boolean":
			if _, ok := v.(bool); ok {
				return true
			}
		case "null":
			if v == nil {
				return true
			}
		case "number":
			if n, ok := v.(json.Number); ok {
				if _, err := strconv.ParseFloat(string(n), 64); err == nil {
					return true // a number beyond a double is JavaScript's Infinity, which Ajv refuses
				}
			}
		case "integer":
			if n, ok := v.(json.Number); ok {
				f, err := strconv.ParseFloat(string(n), 64)
				if err == nil && f == math.Trunc(f) {
					return true
				}
			}
		}
	}
	return false
}

// jsonEqual is deep equality as JavaScript's fast-deep-equal has it on parsed JSON: numbers equal as doubles.
func jsonEqual(a, b any) bool {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, has := y[k]
			if !has || !jsonEqual(v, w) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !jsonEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			return false
		}
		if x == y {
			return true
		}
		// as JavaScript reads them: a number beyond a double is +-Infinity (ParseFloat's range error), one
		// too small for one is 0
		f, _ := strconv.ParseFloat(string(x), 64)
		g, _ := strconv.ParseFloat(string(y), 64)
		return f == g
	default:
		return a == b
	}
}

// ecmaPattern is a schema pattern: an ECMAScript regular expression (u flag) as RE2, which has no lookaround.
// The two catalog patterns with lookahead are matched by hand; any other one with lookaround fails to
// compile.
type ecmaPattern struct {
	source string
	re     *regexp.Regexp
	extra  func(string) bool // a condition the RE2 form cannot state
}

func (p *ecmaPattern) match(s string) bool {
	return (p.extra == nil || p.extra(s)) && p.re.MatchString(s)
}

// The patterns with lookahead: a price table key (any path but cells), and an ISO 8601 duration that is
// not zero and has a number after P and after T.
var lookaheadPatterns = map[string]struct {
	re    string
	extra func(string) bool
}{
	`^(?!cells$)([a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*|parameters(\.[A-Za-z][A-Za-z0-9_]*)+)$`: {
		`^([a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*|parameters(\.[A-Za-z][A-Za-z0-9_]*)+)$`,
		func(s string) bool { return s != "cells" },
	},
	`^(?=.*[1-9])P(?=[0-9]|T[0-9])([0-9]+Y)?([0-9]+M)?([0-9]+W)?([0-9]+D)?(T(?=[0-9])([0-9]+H)?([0-9]+M)?([0-9]+(\.[0-9]+)?S)?)?$`: {
		`^P([0-9]+Y)?([0-9]+M)?([0-9]+W)?([0-9]+D)?(T([0-9]+H)?([0-9]+M)?([0-9]+(\.[0-9]+)?S)?)?$`,
		func(s string) bool {
			if !strings.ContainsAny(s, "123456789") || len(s) < 2 {
				return false
			}
			if s[1] == 'T' && (len(s) < 3 || s[2] < '0' || s[2] > '9') || s[1] != 'T' && (s[1] < '0' || s[1] > '9') {
				return false
			}
			if i := strings.IndexByte(s, 'T'); i >= 0 && (i+1 >= len(s) || s[i+1] < '0' || s[i+1] > '9') {
				return false
			}
			return true
		},
	},
}

// ECMAScript's \s: white space and line terminators.
const ecmaSpace = `\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`

func compileECMA(src string) (*ecmaPattern, error) {
	p := &ecmaPattern{source: src}
	body := src
	if l, ok := lookaheadPatterns[src]; ok {
		body, p.extra = l.re, l.extra
	}
	// ECMAScript's \s, \S and . differ from RE2's: rewrite them.
	var b strings.Builder
	inClass := false
	for i := 0; i < len(body); i++ {
		c := body[i]
		switch {
		case c == '\\' && i+1 < len(body):
			switch body[i+1] {
			case 's':
				if inClass {
					b.WriteString(ecmaSpace)
				} else {
					b.WriteString("[" + ecmaSpace + "]")
				}
			case 'S':
				if inClass {
					return nil, fmt.Errorf("pattern %s: \\S in a class is not supported", src)
				}
				b.WriteString("[^" + ecmaSpace + "]")
			default:
				b.WriteByte(c)
				b.WriteByte(body[i+1])
			}
			i++
		case c == '[' && !inClass:
			inClass = true
			b.WriteByte(c)
		case c == ']' && inClass:
			inClass = false
			b.WriteByte(c)
		case c == '.' && !inClass:
			b.WriteString(`[^\n\r\x{2028}\x{2029}]`)
		case c == '(' && i+2 < len(body) && body[i+1] == '?' && (body[i+2] == '=' || body[i+2] == '!' || body[i+2] == '<'):
			return nil, fmt.Errorf("pattern %s: lookaround is not supported", src)
		default:
			b.WriteByte(c)
		}
	}
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, fmt.Errorf("pattern %s: %w", src, err)
	}
	p.re = re
	return p, nil
}

// ecmaSpaceRune reports whether r is ECMAScript white space or a line terminator (\s).
func ecmaSpaceRune(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// dateTime is ajv-formats' full date-time: a date, t or white space, a time with a zone.
func dateTime(s string) bool {
	sep := -1
	for i, r := range s {
		if r == 't' || r == 'T' || ecmaSpaceRune(r) {
			if sep >= 0 {
				return false
			}
			sep = i
		}
	}
	if sep < 0 {
		return false
	}
	_, size := utf8.DecodeRuneInString(s[sep:])
	return isoDate(s[:sep]) && isoTime(s[sep+size:])
}

var (
	isoDateRE = regexp.MustCompile(`^(\d\d\d\d)-(\d\d)-(\d\d)$`)
	isoTimeRE = regexp.MustCompile(`(?i)^(\d\d):(\d\d):(\d\d(?:\.\d+)?)(z|([+-])(\d\d)(?::?(\d\d))?)?$`)
)

func isoDate(s string) bool {
	m := isoDateRE.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d, _ := strconv.Atoi(m[3])
	days := []int{0, 31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}
	if mo < 1 || mo > 12 {
		return false
	}
	max := days[mo]
	if mo == 2 && y%4 == 0 && (y%100 != 0 || y%400 == 0) {
		max = 29
	}
	return d >= 1 && d <= max
}

func isoTime(s string) bool {
	m := isoTimeRE.FindStringSubmatch(s)
	if m == nil || m[4] == "" {
		return false // a date-time states its zone
	}
	hr, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	sec, _ := strconv.ParseFloat(m[3], 64)
	sign := 1
	if m[5] == "-" {
		sign = -1
	}
	tzH, _ := strconv.Atoi(m[6])
	tzM, _ := strconv.Atoi(m[7])
	if tzH > 23 || tzM > 59 {
		return false
	}
	if hr <= 23 && mi <= 59 && sec < 60 {
		return true
	}
	// a leap second: 23:59:60 UTC
	utcMin := mi - tzM*sign
	utcHr := hr - tzH*sign
	if utcMin < 0 {
		utcHr--
	}
	return (utcHr == 23 || utcHr == -1) && (utcMin == 59 || utcMin == -1) && sec < 61
}
