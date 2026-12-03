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
