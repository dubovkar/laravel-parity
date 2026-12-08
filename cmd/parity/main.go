// Command parity compares two backends on a set of requests.
//
//	parity -config parity.json [-report report.json] [-quiet]
//
// Exit status: 0 when every request matched (known differences allowed),
// 1 when at least one did not, 2 on configuration errors.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"

	parity "github.com/dubovkar/laravel-parity"
)

func main() {
	config := flag.String("config", "parity.json", "path to the JSON config")
	report := flag.String("report", "", "write the full JSON report to this file")
	quiet := flag.Bool("quiet", false, "print only failures and the summary")
	flag.Parse()

	cfg, err := parity.LoadConfig(*config)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	rep, err := parity.Run(context.Background(), cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	for _, r := range rep.Results {
		switch {
		case !r.Passed():
			fmt.Printf("FAIL  %-10s %-28s %s %s  [%d vs %d]\n", r.Profile, r.Case, r.Method, r.URL, r.BaselineStatus, r.CandidateStatus)
			if r.Error != "" {
				fmt.Printf("      error: %s\n", r.Error)
			}
			if r.BackendMismatch {
				got := r.CandidateBy
				if got == "" {
					got = "no backend header"
				}
				fmt.Printf("      backend: expected %s, got %s\n", r.ExpectedBackend, got)
			}
			for _, d := range r.Differences {
				fmt.Printf("      %s\n", d)
			}
		case len(r.KnownReasons) > 0 && !*quiet:
			fmt.Printf("KNOWN %-10s %-28s %s %s  (%s)\n", r.Profile, r.Case, r.Method, r.URL, r.KnownReasons[0])
		case !*quiet:
			fmt.Printf("ok    %-10s %-28s %s %s\n", r.Profile, r.Case, r.Method, r.URL)
		}
	}
	fmt.Printf("\n%d requests: %d passed (%d with known differences), %d failed\n", rep.Total, rep.Passed, rep.Known, rep.Failed)
	if rep.BackendMismatches > 0 {
		fmt.Printf("%d answered by an unexpected backend\n", rep.BackendMismatches)
	}
	if len(rep.Backends) > 0 {
		keys := make([]string, 0, len(rep.Backends))
		for k := range rep.Backends {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Println("candidate answered by:")
		for _, k := range keys {
			fmt.Printf("  %-40s %d\n", k, rep.Backends[k])
		}
	}
	if *report != "" {
		b, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(*report, b, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}
	if !rep.OK() {
		os.Exit(1)
	}
}
