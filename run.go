package parity

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// Config describes a parity run. It is usually loaded from a JSON file.
type Config struct {
	// Baseline is the reference backend (the Laravel PHP app).
	Baseline Target `json:"baseline"`
	// Candidate is the backend under test (the Laravel Go app).
	Candidate Target `json:"candidate"`
	// Headers are sent with every request (e.g. Accept: application/json).
	Headers map[string]string `json:"headers"`
	// Profiles are identities to replay the cases as (users, roles, tenants).
	Profiles []Profile `json:"profiles"`
	// Cases are the requests to compare.
	Cases []Case `json:"cases"`
	// Compare controls the JSON comparison.
	Compare Options `json:"compare"`
	// Known lists accepted differences (for example a bug in the baseline
	// that the candidate deliberately fixes). They are reported, not failed.
	Known []Known `json:"known"`
	// Order is "baseline-first" (default) or "candidate-first". Baseline
	// first matters when the baseline may write state the candidate reads,
	// such as a value remembered in the session.
	Order string `json:"order"`
	// BackendHeader is a response header naming the backend that answered
	// (laravel-go-bridge sets X-Backend). Used to count fallbacks and to
	// check ExpectBackend.
	BackendHeader string `json:"backend_header"`
	// ExpectBackend is the backend every candidate response must come from
	// unless a case or variant says otherwise, e.g. "go". Empty means no
	// check. See BackendMatches for how values are compared.
	ExpectBackend string `json:"expect_backend"`
	// Timeout per request (default 30s).
	Timeout Duration `json:"timeout"`
}

// Target is a backend base URL.
type Target struct {
	URL string `json:"url"`
}

// Profile is an identity: host (tenant), cookies and headers.
type Profile struct {
	Name string `json:"name"`
	// Host is sent as the Host header (e.g. "acme.localhost"), so both
	// backends resolve the same tenant.
	Host    string            `json:"host"`
	Headers map[string]string `json:"headers"`
	Cookies map[string]string `json:"cookies"`
	// CookieJar is a Netscape cookie file (curl -c) to read cookies from.
	CookieJar string `json:"cookie_jar"`
}

// Case is one request, optionally expanded over several query variants.
type Case struct {
	Name   string `json:"name"`
	Method string `json:"method"`
	Path   string `json:"path"`
	// Variants are query strings appended to Path, e.g. ["q=ab", "q=380"].
	// Empty means one request with no extra query.
	Variants []string `json:"variants"`
	Body     string   `json:"body"`
	// Profiles restricts the case to these profile names (empty = all).
	Profiles []string `json:"profiles"`
	// Compare overrides the global options for this case (merged).
	Compare *Options `json:"compare"`
	// ExpectBackend overrides Config.ExpectBackend for this case: "go" for a
	// migrated route, "php" for one that must still be served by PHP.
	ExpectBackend string `json:"expect_backend"`
	// ExpectBackendVariants overrides the expectation per variant, keyed by
	// the variant exactly as written in Variants (use "" for the request
	// without a query) — for requests the new backend deliberately hands
	// back, such as a filter it does not support yet.
	ExpectBackendVariants map[string]string `json:"expect_backend_variants"`
}

// Known is an accepted difference.
type Known struct {
	// Case name and Path (pattern with "*" and a trailing "**") the
	// difference occurs at.
	Case string `json:"case"`
	// Variant limits the entry to requests whose query contains this text
	// (as written in the config, before encoding), e.g. "date=2026-06-20".
	// Empty means every variant of the case.
	Variant string `json:"variant"`
	Path    string `json:"path"`
	Reason  string `json:"reason"`
}

// Duration is a time.Duration that reads "30s" style JSON strings.
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	d.Duration = v
	return err
}

// Result is the outcome of one request pair.
type Result struct {
	Case            string `json:"case"`
	Profile         string `json:"profile"`
	Method          string `json:"method"`
	URL             string `json:"url"`
	BaselineStatus  int    `json:"baseline_status"`
	CandidateStatus int    `json:"candidate_status"`
	CandidateBy     string `json:"candidate_backend,omitempty"`
	// ExpectedBackend is the backend the candidate response had to come
	// from; BackendMismatch is set when it came from another one.
	ExpectedBackend string       `json:"expected_backend,omitempty"`
	BackendMismatch bool         `json:"backend_mismatch,omitempty"`
	Differences     []Difference `json:"differences,omitempty"`
	KnownReasons    []string     `json:"known_reasons,omitempty"`
	Error           string       `json:"error,omitempty"`
}

// Passed reports whether the pair matched (known differences allowed) and
// the candidate answered from the expected backend.
func (r Result) Passed() bool {
	return r.Error == "" && r.BaselineStatus == r.CandidateStatus && len(r.Differences) == 0 && !r.BackendMismatch
}

// BackendMatches reports whether a backend header value satisfies an
// expectation. The comparison is by backend name — the text before " (" —
// so "php" accepts "php" and "php (fallback: unsupported filter)", and "go"
// accepts "go (fallback refused)". An expectation that itself contains a
// parenthesised detail must match the header exactly. Case is ignored.
func BackendMatches(expected, got string) bool {
	expected, got = strings.TrimSpace(expected), strings.TrimSpace(got)
	if strings.Contains(expected, "(") {
		return strings.EqualFold(expected, got)
	}
	name, _, _ := strings.Cut(got, " (")
	return strings.EqualFold(expected, strings.TrimSpace(name))
}

// expectedBackend resolves the expectation for one request: variant, then
// case, then config.
func expectedBackend(cfg *Config, cs Case, variant string) string {
	if b, ok := cs.ExpectBackendVariants[variant]; ok {
		return b
	}
	if cs.ExpectBackend != "" {
		return cs.ExpectBackend
	}
	return cfg.ExpectBackend
}

// Report summarises a run.
type Report struct {
	Results []Result `json:"results"`
	Total   int      `json:"total"`
	Passed  int      `json:"passed"`
	Failed  int      `json:"failed"`
	Known   int      `json:"known"`
	// BackendMismatches counts requests the candidate answered from another
	// backend than expected (they are also counted in Failed).
	BackendMismatches int            `json:"backend_mismatches"`
	Backends          map[string]int `json:"candidate_backends,omitempty"`
}

// OK reports whether the run has no failures.
func (r Report) OK() bool { return r.Failed == 0 }

// LoadConfig reads a JSON config file.
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("parity: %s: %w", path, err)
	}
	return &c, nil
}

// Run executes every case for every matching profile against both targets.
func Run(ctx context.Context, cfg *Config) (*Report, error) {
	if cfg.Baseline.URL == "" || cfg.Candidate.URL == "" {
		return nil, fmt.Errorf("parity: baseline.url and candidate.url are required")
	}
	if err := checkExpectations(cfg); err != nil {
		return nil, err
	}
	if len(cfg.Profiles) == 0 {
		cfg.Profiles = []Profile{{Name: "anonymous"}}
	}
	timeout := cfg.Timeout.Duration
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	client := &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	rep := &Report{Backends: map[string]int{}}
	for _, p := range cfg.Profiles {
		cookies, err := profileCookies(p)
		if err != nil {
			return nil, err
		}
		for _, cs := range cfg.Cases {
			if len(cs.Profiles) > 0 && !contains(cs.Profiles, p.Name) {
				continue
			}
			variants := cs.Variants
			if len(variants) == 0 {
				variants = []string{""}
			}
			opts := merge(cfg.Compare, cs.Compare)
			for _, v := range variants {
				res := pair(ctx, client, cfg, p, cookies, cs, v, opts)
				rep.Results = append(rep.Results, res)
				rep.Total++
				if res.BackendMismatch {
					rep.BackendMismatches++
				}
				if cfg.BackendHeader != "" && res.CandidateBy != "" {
					rep.Backends[res.CandidateBy]++
				}
				switch {
				case res.Passed() && len(res.KnownReasons) > 0:
					rep.Passed++
					rep.Known++
				case res.Passed():
					rep.Passed++
				default:
					rep.Failed++
				}
			}
		}
	}
	return rep, nil
}

func pair(ctx context.Context, client *http.Client, cfg *Config, p Profile, cookies map[string]string, cs Case, variant string, opts Options) Result {
	method := cs.Method
	if method == "" {
		method = http.MethodGet
	}
	path := cs.Path
	if variant != "" {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		path += sep + EncodeQuery(variant)
	}
	res := Result{Case: cs.Name, Profile: p.Name, Method: method, URL: path}
	type out struct {
		status  int
		body    []byte
		backend string
		err     error
	}
	call := func(base string) out {
		req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, strings.NewReader(cs.Body))
		if err != nil {
			return out{err: err}
		}
		for k, v := range cfg.Headers {
			req.Header.Set(k, v)
		}
		for k, v := range p.Headers {
			req.Header.Set(k, v)
		}
		if p.Host != "" {
			req.Host = p.Host
		}
		names := make([]string, 0, len(cookies))
		for k := range cookies {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			req.AddCookie(&http.Cookie{Name: k, Value: cookies[k]})
		}
		resp, err := client.Do(req)
		if err != nil {
			return out{err: err}
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return out{status: resp.StatusCode, body: b, backend: resp.Header.Get(cfg.BackendHeader), err: err}
	}
	var a, b out
	if cfg.Order == "candidate-first" {
		b, a = call(cfg.Candidate.URL), call(cfg.Baseline.URL)
	} else {
		a, b = call(cfg.Baseline.URL), call(cfg.Candidate.URL)
	}
	res.BaselineStatus, res.CandidateStatus, res.CandidateBy = a.status, b.status, b.backend
	if want := expectedBackend(cfg, cs, variant); want != "" && b.err == nil {
		res.ExpectedBackend = want
		res.BackendMismatch = !BackendMatches(want, b.backend)
	}
	if a.err != nil || b.err != nil {
		res.Error = fmt.Sprintf("baseline: %v; candidate: %v", a.err, b.err)
		return res
	}
	diffs, err := Compare(a.body, b.body, opts)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	for _, d := range diffs {
		if reason, ok := known(cfg.Known, cs.Name, variant, d.Path); ok {
			res.KnownReasons = append(res.KnownReasons, reason)
			continue
		}
		res.Differences = append(res.Differences, d)
	}
	return res
}

// EncodeQuery percent-encodes a human-written query variant such as
// "q=ан  петр&active_only=1": pairs are split on "&" and the first "=",
// and each key and value is encoded, so spaces, "+", non-ASCII text and
// other reserved characters reach the server exactly as written ("+" stays
// a literal plus). Values that are already percent-encoded are kept as is.
func EncodeQuery(variant string) string {
	parts := strings.Split(variant, "&")
	for i, p := range parts {
		k, v, hasValue := strings.Cut(p, "=")
		k, v = encodeComponent(k), encodeComponent(v)
		if hasValue {
			parts[i] = k + "=" + v
		} else {
			parts[i] = k
		}
	}
	return strings.Join(parts, "&")
}

func encodeComponent(s string) string {
	if alreadyEncoded(s) {
		return s
	}
	return url.QueryEscape(s)
}

// alreadyEncoded reports whether s contains a valid %XX escape and no
// characters that would need encoding, i.e. the author encoded it.
func alreadyEncoded(s string) bool {
	if !strings.Contains(s, "%") {
		return false
	}
	dec, err := url.QueryUnescape(s)
	return err == nil && dec != s && !strings.ContainsAny(s, " +")
}

// checkExpectations rejects configs whose backend expectations can never be
// checked: no backend_header, or a variant key that is not one of the
// case's variants (a typo would otherwise silently disable the override).
func checkExpectations(cfg *Config) error {
	uses := cfg.ExpectBackend != ""
	for _, cs := range cfg.Cases {
		if cs.ExpectBackend != "" || len(cs.ExpectBackendVariants) > 0 {
			uses = true
		}
		for v := range cs.ExpectBackendVariants {
			if (len(cs.Variants) == 0 && v == "") || contains(cs.Variants, v) {
				continue
			}
			return fmt.Errorf("parity: case %q: expect_backend_variants key %q is not one of its variants", cs.Name, v)
		}
	}
	if uses && cfg.BackendHeader == "" {
		return fmt.Errorf("parity: expect_backend needs backend_header (e.g. \"X-Backend\")")
	}
	return nil
}

func known(list []Known, caseName, variant, path string) (string, bool) {
	for _, k := range list {
		if (k.Case == "" || k.Case == caseName) &&
			(k.Variant == "" || strings.Contains(variant, k.Variant)) &&
			(k.Path == "" || matchPath(k.Path, path)) {
			return k.Reason, true
		}
	}
	return "", false
}

func merge(base Options, over *Options) Options {
	if over == nil {
		return base
	}
	m := base
	m.IgnorePaths = append(append([]string{}, base.IgnorePaths...), over.IgnorePaths...)
	m.UnorderedPaths = append(append([]string{}, base.UnorderedPaths...), over.UnorderedPaths...)
	m.Rewrites = append(append([]Rewrite{}, base.Rewrites...), over.Rewrites...)
	if over.Epsilon != 0 {
		m.Epsilon = over.Epsilon
	}
	return m
}

func profileCookies(p Profile) (map[string]string, error) {
	out := map[string]string{}
	if p.CookieJar != "" {
		f, err := os.Open(p.CookieJar)
		if err != nil {
			return nil, fmt.Errorf("parity: profile %s: %w", p.Name, err)
		}
		defer f.Close()
		jar, err := ParseCookieJar(f)
		if err != nil {
			return nil, err
		}
		for k, v := range jar {
			out[k] = v
		}
	}
	for k, v := range p.Cookies {
		out[k] = v
	}
	return out, nil
}

// ParseCookieJar reads a Netscape cookie file (as written by curl -c),
// including "#HttpOnly_" lines. Later entries win.
func ParseCookieJar(r io.Reader) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		line = strings.TrimPrefix(line, "#HttpOnly_")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 7 {
			continue
		}
		out[f[5]] = f[6] // sent exactly as stored, like curl -b

	}
	return out, sc.Err()
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
