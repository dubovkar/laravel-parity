package parity

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func diffs(t *testing.T, a, b string, o Options) []Difference {
	t.Helper()
	d, err := Compare([]byte(a), []byte(b), o)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestCompareSemanticEquality(t *testing.T) {
	cases := []struct{ a, b string }{
		{`{"a":1,"b":2}`, `{"b":2,"a":1}`},              // key order
		{`{"w":100.0,"x":1e2}`, `{"w":100,"x":100}`},    // number formatting
		{`{"s":"Ольга"}`, `{"s":"Ольга"}`},              // unicode escaping
		{`{"u":"http:\/\/x\/y"}`, `{"u":"http://x/y"}`}, // slash escaping
		{`[]`, `[]`},
		{`null`, `null`},
	}
	for _, c := range cases {
		if d := diffs(t, c.a, c.b, Options{}); len(d) != 0 {
			t.Errorf("%s vs %s: %v", c.a, c.b, d)
		}
	}
}

func TestCompareFindsDifferences(t *testing.T) {
	cases := []struct {
		a, b, path string
	}{
		{`{"a":1}`, `{"a":2}`, "$.a"},
		{`{"a":1}`, `{"a":"1"}`, "$.a"},
		{`{"a":null}`, `{"a":0}`, "$.a"},
		{`{"a":1}`, `{}`, "$.a"},
		{`{}`, `{"b":1}`, "$.b"},
		{`{"l":[1,2]}`, `{"l":[1,2,3]}`, "$.l"},
		{`{"l":[{"t":1},{"t":2}]}`, `{"l":[{"t":1},{"t":3}]}`, "$.l[1].t"},
		{`{"o":{}}`, `{"o":[]}`, "$.o"},
	}
	for _, c := range cases {
		d := diffs(t, c.a, c.b, Options{})
		if len(d) != 1 || d[0].Path != c.path {
			t.Errorf("%s vs %s: got %v, want one difference at %s", c.a, c.b, d, c.path)
		}
	}
}

func TestIgnoreUnorderedRewriteEpsilon(t *testing.T) {
	o := Options{
		IgnorePaths:    []string{"$.today", "$.items[*].ts"},
		UnorderedPaths: []string{"$.tags"},
		Rewrites:       []Rewrite{{Pattern: `:80\d\d`, Replace: ":PORT"}},
		Epsilon:        1e-9,
	}
	a := `{"today":"2026-01-01","items":[{"ts":1,"v":1}],"tags":["x","y","y"],"url":"http://h:8011/c/1","f":0.30000000000000004}`
	b := `{"today":"2026-01-02","items":[{"ts":2,"v":1}],"tags":["y","x","y"],"url":"http://h:8090/c/1","f":0.3}`
	if d := diffs(t, a, b, o); len(d) != 0 {
		t.Fatalf("expected equal, got %v", d)
	}
	if d := diffs(t, `{"tags":["x","y"]}`, `{"tags":["x","x"]}`, o); len(d) == 0 {
		t.Fatal("multiset difference not detected")
	}
}

func TestRawBodies(t *testing.T) {
	if d := diffs(t, "<html>a</html>", "<html>a</html>", Options{}); len(d) != 0 {
		t.Fatal(d)
	}
	if d := diffs(t, "<html>a</html>", `{"a":1}`, Options{}); len(d) != 1 {
		t.Fatal("raw vs JSON must differ")
	}
}

func TestParseCookieJar(t *testing.T) {
	jar := "# Netscape HTTP Cookie File\n" +
		"acme.localhost\tFALSE\t/\tFALSE\t0\tXSRF-TOKEN\tabc%3D\n" +
		"#HttpOnly_acme.localhost\tFALSE\t/\tFALSE\t0\tlaravel_session\teyJ%3D%3D\n"
	got, err := ParseCookieJar(strings.NewReader(jar))
	if err != nil {
		t.Fatal(err)
	}
	if got["laravel_session"] != "eyJ%3D%3D" || got["XSRF-TOKEN"] != "abc%3D" {
		t.Fatalf("jar = %v", got)
	}
}

func TestRunAgainstTwoServers(t *testing.T) {
	handler := func(port string, bug bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Host != "acme.localhost" || r.Header.Get("Accept") != "application/json" {
				http.Error(w, "bad host/header", 400)
				return
			}
			if c, err := r.Cookie("laravel_session"); err != nil || c.Value != "s1" {
				w.WriteHeader(401)
				w.Write([]byte(`{"error":"Unauthenticated"}`))
				return
			}
			w.Header().Set("X-Backend", "go")
			switch r.URL.Query().Get("q") {
			case "same":
				w.Write([]byte(`{"items":[{"id":1,"url":"http://acme.localhost:` + port + `/c/1"}]}`))
			case "differs":
				if bug {
					w.Write([]byte(`{"total":3}`))
				} else {
					w.Write([]byte(`{"total":4}`))
				}
			case "known":
				if bug {
					w.Write([]byte(`{"list":[1,1]}`))
				} else {
					w.Write([]byte(`{"list":[1,2]}`))
				}
			}
		}
	}
	php := httptest.NewServer(handler("8011", true))
	defer php.Close()
	goSrv := httptest.NewServer(handler("8090", false))
	defer goSrv.Close()

	dir := t.TempDir()
	jarPath := filepath.Join(dir, "jar.txt")
	os.WriteFile(jarPath, []byte("acme.localhost\tFALSE\t/\tFALSE\t0\tlaravel_session\ts1\n"), 0o600)

	cfg := &Config{
		Baseline:      Target{URL: php.URL},
		Candidate:     Target{URL: goSrv.URL},
		Headers:       map[string]string{"Accept": "application/json"},
		BackendHeader: "X-Backend",
		Profiles: []Profile{
			{Name: "owner", Host: "acme.localhost", CookieJar: jarPath},
			{Name: "guest", Host: "acme.localhost"},
		},
		Compare: Options{Rewrites: []Rewrite{{Pattern: `:\d+/`, Replace: "/"}}},
		Cases: []Case{
			{Name: "search", Path: "/api/search", Variants: []string{"q=same", "q=differs", "q=known"}},
		},
		Known: []Known{{Case: "search", Path: "$.list[1]", Reason: "baseline bug"}},
	}
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	// owner: same ok, differs FAIL, known ok(known); guest: 3× 401 == 401 ok.
	if rep.Total != 6 || rep.Failed != 1 || rep.Known != 1 || rep.OK() {
		t.Fatalf("report: total=%d failed=%d known=%d", rep.Total, rep.Failed, rep.Known)
	}
	for _, r := range rep.Results {
		if r.Profile == "owner" && strings.Contains(r.URL, "differs") {
			if r.Passed() || len(r.Differences) != 1 || r.Differences[0].Path != "$.total" {
				t.Fatalf("differs: %+v", r)
			}
		}
	}
	if rep.Backends["go"] != 3 {
		t.Fatalf("backend counts: %v", rep.Backends)
	}
}

func TestLoadExampleConfig(t *testing.T) {
	cfg, err := LoadConfig("testdata/example.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Cases) != 3 || cfg.Timeout.Seconds() != 30 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if _, err := LoadConfig(writeTemp(t, `{"baseline":{"url":"x"},"typo":1}`)); err == nil {
		t.Fatal("unknown fields must be rejected")
	}
}

func writeTemp(t *testing.T, s string) string {
	p := filepath.Join(t.TempDir(), "c.json")
	os.WriteFile(p, []byte(s), 0o600)
	return p
}

func TestEncodeQuery(t *testing.T) {
	for in, want := range map[string]string{
		"q=ан":                 "q=%D0%B0%D0%BD",
		"q=ан  петр":           "q=%D0%B0%D0%BD++%D0%BF%D0%B5%D1%82%D1%80",
		"q=+38 (050)":          "q=%2B38+%28050%29",
		"q=0 ан&active_only=1": "q=0+%D0%B0%D0%BD&active_only=1",
		"q=":                   "q=",
		"flag":                 "flag",
		"q=%D0%B0%D0%BD":       "q=%D0%B0%D0%BD", // already encoded
		"month=2026-09":        "month=2026-09",
	} {
		if got := EncodeQuery(in); got != want {
			t.Errorf("EncodeQuery(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRunSendsEncodedQuery(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Query().Get("q"))
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	cfg := &Config{Baseline: Target{URL: srv.URL}, Candidate: Target{URL: srv.URL},
		Cases: []Case{{Name: "c", Path: "/x", Variants: []string{"q=ан  петр", "q=+38 (050)"}}}}
	rep, err := Run(context.Background(), cfg)
	if err != nil || !rep.OK() {
		t.Fatalf("run: %v %+v", err, rep)
	}
	want := []string{"ан  петр", "ан  петр", "+38 (050)", "+38 (050)"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("server saw %q, want %q", got, want)
		}
	}
}

func TestPathPatterns(t *testing.T) {
	for _, c := range []struct {
		pattern, path string
		want          bool
	}{
		{"$.a[*].b", "$.a[3].b", true},
		{"$.a[*].b", "$.a[3].c", false},
		{"$.a[*].**", "$.a[3].b.c.d", true},
		{"$.a[*].**", "$.a[3]", true},
		{"$.a[*].**", "$.x[3].b", false},
		{"$.a.**", "$.a", true},
		{"$.a", "$.a.b", false},
	} {
		if got := matchPath(c.pattern, c.path); got != c.want {
			t.Errorf("matchPath(%q, %q) = %v, want %v", c.pattern, c.path, got, c.want)
		}
	}
}

func TestKnownVariantFilter(t *testing.T) {
	list := []Known{{Case: "c", Variant: "date=2026-06-20", Path: "$.x.**", Reason: "bug"}}
	if _, ok := known(list, "c", "date=2026-06-20&branch_id=0", "$.x.y"); !ok {
		t.Fatal("matching variant must be known")
	}
	if _, ok := known(list, "c", "date=2026-06-21", "$.x.y"); ok {
		t.Fatal("other variants must not be masked")
	}
}

func TestBackendMatches(t *testing.T) {
	cases := []struct {
		want, got string
		ok        bool
	}{
		{"go", "go", true},
		{"go", "Go", true},
		{"go", "go (fallback refused)", true},
		{"go", "php", false},
		{"go", "php (fallback: session-write)", false},
		{"go", "", false},
		{"php", "php", true},
		{"php", "php (fallback: unsupported filter)", true},
		{"php", "go", false},
		{"php", "phpx", false},
		{"php (fallback: unsupported filter)", "php (fallback: unsupported filter)", true},
		{"php (fallback: unsupported filter)", "php (fallback: session-write)", false},
		{"php (fallback: unsupported filter)", "php", false},
	}
	for _, c := range cases {
		if got := BackendMatches(c.want, c.got); got != c.ok {
			t.Errorf("BackendMatches(%q, %q) = %v, want %v", c.want, c.got, got, c.ok)
		}
	}
}

// The candidate answers the same body either way, so only the backend check
// can tell a migrated route from one PHP still serves.
func TestRunExpectBackend(t *testing.T) {
	body := `{"ok":true}`
	php := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(body))
	}))
	defer php.Close()
	cand := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/legacy":
			w.Header().Set("X-Backend", "php")
		case r.URL.Query().Get("filter") == "tags":
			w.Header().Set("X-Backend", "php (fallback: unsupported filter)")
		case r.URL.Path == "/silent":
			// no header: the request never reached the bridge
		case r.URL.Query().Get("q") == "slip":
			w.Header().Set("X-Backend", "php (fallback: session-write)")
		default:
			w.Header().Set("X-Backend", "go")
		}
		w.Write([]byte(body))
	}))
	defer cand.Close()

	cfg := &Config{
		Baseline:      Target{URL: php.URL},
		Candidate:     Target{URL: cand.URL},
		BackendHeader: "X-Backend",
		ExpectBackend: "go",
		Cases: []Case{
			{Name: "search", Path: "/search", Variants: []string{"q=an", "q=slip", "filter=tags"},
				ExpectBackendVariants: map[string]string{"filter=tags": "php"}},
			{Name: "legacy", Path: "/legacy", ExpectBackend: "php"},
			{Name: "silent", Path: "/silent"},
		},
	}
	rep, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		expected string
		mismatch bool
	}{
		"/search?q=an":        {"go", false},
		"/search?q=slip":      {"go", true},   // fell back although it should not
		"/search?filter=tags": {"php", false}, // deliberate fallback
		"/legacy":             {"php", false}, // still on PHP on purpose
		"/silent":             {"go", true},   // no header at all
	}
	for _, r := range rep.Results {
		w, ok := want[r.URL]
		if !ok {
			t.Fatalf("unexpected request %s", r.URL)
		}
		if r.ExpectedBackend != w.expected || r.BackendMismatch != w.mismatch || r.Passed() == w.mismatch {
			t.Errorf("%s: expected=%q mismatch=%v passed=%v, want expected=%q mismatch=%v",
				r.URL, r.ExpectedBackend, r.BackendMismatch, r.Passed(), w.expected, w.mismatch)
		}
	}
	if rep.Total != 5 || rep.Failed != 2 || rep.BackendMismatches != 2 || rep.OK() {
		t.Fatalf("report: total=%d failed=%d mismatches=%d", rep.Total, rep.Failed, rep.BackendMismatches)
	}
}

func TestRunWithoutExpectationIgnoresBackend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Backend", "php (fallback: whatever)")
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	rep, err := Run(context.Background(), &Config{
		Baseline: Target{URL: srv.URL}, Candidate: Target{URL: srv.URL},
		BackendHeader: "X-Backend", Cases: []Case{{Name: "a", Path: "/a"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() || rep.BackendMismatches != 0 || rep.Results[0].ExpectedBackend != "" {
		t.Fatalf("expected no backend check: %+v", rep.Results[0])
	}
}

func TestExpectBackendConfigErrors(t *testing.T) {
	base := func() *Config {
		return &Config{Baseline: Target{URL: "http://a"}, Candidate: Target{URL: "http://b"}, BackendHeader: "X-Backend"}
	}
	c := base()
	c.BackendHeader = ""
	c.Cases = []Case{{Name: "a", Path: "/a", ExpectBackend: "go"}}
	if _, err := Run(context.Background(), c); err == nil || !strings.Contains(err.Error(), "backend_header") {
		t.Fatalf("missing backend_header: %v", err)
	}
	c = base()
	c.Cases = []Case{{Name: "a", Path: "/a", Variants: []string{"q=1"}, ExpectBackendVariants: map[string]string{"q=2": "php"}}}
	if _, err := Run(context.Background(), c); err == nil || !strings.Contains(err.Error(), `"q=2"`) {
		t.Fatalf("unknown variant key: %v", err)
	}
	c = base()
	c.Cases = []Case{{Name: "a", Path: "/a", ExpectBackendVariants: map[string]string{"": "php"}}}
	if err := checkExpectations(c); err != nil {
		t.Fatalf("empty key for a case without variants must be accepted: %v", err)
	}
}
