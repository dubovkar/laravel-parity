package parity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Difference is one place where two JSON documents disagree.
type Difference struct {
	// Path is a JSONPath-like location, e.g. "$.rooms[2].appointments[0].top".
	Path      string `json:"path"`
	Baseline  string `json:"baseline"`
	Candidate string `json:"candidate"`
}

func (d Difference) String() string {
	return fmt.Sprintf("%s: %s != %s", d.Path, d.Baseline, d.Candidate)
}

// Rewrite replaces matches of Pattern in every string value (and in raw
// non-JSON bodies) before comparing — for values that legitimately differ
// between the two backends, such as the port in absolute URLs.
type Rewrite struct {
	Pattern string `json:"pattern"`
	Replace string `json:"replace"`
	re      *regexp.Regexp
}

// Options control how documents are compared.
type Options struct {
	// IgnorePaths are paths whose values are not compared. A "*" segment
	// matches any key or index: "$.items[*].created_at".
	IgnorePaths []string `json:"ignore_paths"`
	// UnorderedPaths are arrays compared as multisets: "$.tags".
	UnorderedPaths []string `json:"unordered_paths"`
	// Rewrites apply to string values on both sides.
	Rewrites []Rewrite `json:"rewrites"`
	// Epsilon tolerates float rounding (0 = exact). 100 and 100.0 are always equal.
	Epsilon float64 `json:"epsilon"`
	// MaxDifferences stops collecting after this many (0 = 50).
	MaxDifferences int `json:"max_differences"`
}

func (o *Options) compile() error {
	for i := range o.Rewrites {
		re, err := regexp.Compile(o.Rewrites[i].Pattern)
		if err != nil {
			return fmt.Errorf("parity: rewrite %q: %w", o.Rewrites[i].Pattern, err)
		}
		o.Rewrites[i].re = re
	}
	if o.MaxDifferences == 0 {
		o.MaxDifferences = 50
	}
	return nil
}

// Compare decodes two bodies and returns their semantic differences:
// object key order, number formatting (100 vs 100.0 vs 1e2) and string
// escaping ("А" vs "А", "\/" vs "/") are not differences. Bodies
// that are not JSON are compared as text after rewrites.
func Compare(baseline, candidate []byte, opts Options) ([]Difference, error) {
	if err := opts.compile(); err != nil {
		return nil, err
	}
	a, errA := decode(baseline)
	b, errB := decode(candidate)
	if errA != nil || errB != nil {
		x, y := opts.rewrite(string(baseline)), opts.rewrite(string(candidate))
		if x == y {
			return nil, nil
		}
		return []Difference{{Path: "$ (raw body)", Baseline: clip(x), Candidate: clip(y)}}, nil
	}
	c := &comparer{opts: opts}
	c.walk("$", a, b)
	return c.out, nil
}

func decode(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if d.More() {
		return nil, fmt.Errorf("trailing data")
	}
	return v, nil
}

type comparer struct {
	opts Options
	out  []Difference
}

func (c *comparer) add(path string, a, b any) {
	if len(c.out) < c.opts.MaxDifferences {
		c.out = append(c.out, Difference{Path: path, Baseline: show(a), Candidate: show(b)})
	}
}

func (c *comparer) walk(path string, a, b any) {
	if matchAny(c.opts.IgnorePaths, path) || len(c.out) >= c.opts.MaxDifferences {
		return
	}
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			c.add(path, a, b)
			return
		}
		keys := map[string]bool{}
		for k := range x {
			keys[k] = true
		}
		for k := range y {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			p := path + "." + k
			va, inA := x[k]
			vb, inB := y[k]
			switch {
			case matchAny(c.opts.IgnorePaths, p):
			case !inA:
				c.add(p, "(missing)", vb)
			case !inB:
				c.add(p, va, "(missing)")
			default:
				c.walk(p, va, vb)
			}
		}
	case []any:
		y, ok := b.([]any)
		if !ok {
			c.add(path, a, b)
			return
		}
		if len(x) != len(y) {
			c.add(path, fmt.Sprintf("array(%d)", len(x)), fmt.Sprintf("array(%d)", len(y)))
			return
		}
		if matchAny(c.opts.UnorderedPaths, path) {
			c.unordered(path, x, y)
			return
		}
		for i := range x {
			c.walk(path+"["+strconv.Itoa(i)+"]", x[i], y[i])
		}
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			c.add(path, a, b)
			return
		}
		fa, errA := x.Float64()
		fb, errB := y.Float64()
		if errA != nil || errB != nil || math.Abs(fa-fb) > c.opts.Epsilon {
			c.add(path, a, b)
		}
	case string:
		y, ok := b.(string)
		if !ok || c.opts.rewrite(x) != c.opts.rewrite(y) {
			c.add(path, a, b)
		}
	default: // bool, nil
		if a != b {
			c.add(path, a, b)
		}
	}
}

func (c *comparer) unordered(path string, x, y []any) {
	canon := func(v any) string {
		b, _ := json.Marshal(normalize(v, c.opts))
		return string(b)
	}
	counts := map[string]int{}
	for _, v := range x {
		counts[canon(v)]++
	}
	for _, v := range y {
		counts[canon(v)]--
	}
	for k, n := range counts {
		if n != 0 {
			c.add(path+"[*]", fmt.Sprintf("%s ×%d more", clip(k), max(n, 0)), fmt.Sprintf("×%d more", max(-n, 0)))
			return
		}
	}
}

// normalize makes a value canonical for multiset comparison.
func normalize(v any, o Options) any {
	switch t := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, val := range t {
			out[k] = normalize(val, o)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = normalize(t[i], o)
		}
		return out
	case json.Number:
		f, _ := t.Float64()
		return f
	case string:
		return o.rewrite(t)
	}
	return v
}

func (o Options) rewrite(s string) string {
	for _, r := range o.Rewrites {
		if r.re != nil {
			s = r.re.ReplaceAllString(s, r.Replace)
		}
	}
	return s
}

func matchAny(patterns []string, path string) bool {
	for _, p := range patterns {
		if matchPath(p, path) {
			return true
		}
	}
	return false
}

// matchPath matches "$.a[*].b" style patterns segment by segment. "*"
// matches one key or index; a trailing "**" matches any remaining depth
// (including none): "$.items[*].**".
func matchPath(pattern, path string) bool {
	ps, xs := split(pattern), split(path)
	for i, p := range ps {
		if p == "**" && i == len(ps)-1 {
			return len(xs) >= i
		}
		if i >= len(xs) || (p != "*" && p != xs[i]) {
			return false
		}
	}
	return len(ps) == len(xs)
}

func split(p string) []string {
	p = strings.ReplaceAll(p, "[", ".")
	p = strings.ReplaceAll(p, "]", "")
	return strings.Split(p, ".")
}

func show(v any) string {
	switch t := v.(type) {
	case string:
		if t == "(missing)" {
			return t
		}
		return clip(strconv.Quote(t))
	case nil:
		return "null"
	case map[string]any:
		return fmt.Sprintf("object(%d keys)", len(t))
	case []any:
		return fmt.Sprintf("array(%d)", len(t))
	}
	return clip(fmt.Sprint(v))
}

func clip(s string) string {
	if r := []rune(s); len(r) > 120 {
		return string(r[:117]) + "..."
	}
	return s
}
