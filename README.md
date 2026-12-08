# laravel-parity

**Prove that a ported endpoint behaves exactly like the original.** parity replays the same requests
against two backends — the Laravel PHP app and the new code for the same routes (Laravel Go, Laravel
Rust, or anything that speaks HTTP), whether you move the whole app or only its heaviest routes — as several users and tenants, compares the JSON responses
semantically, and fails your CI when they differ.

> **Work in progress — not ready for production.** Configuration format may change before 0.1.
> Unofficial community tool, not affiliated with the Laravel team.

## What problem it solves

When you move an endpoint from Laravel PHP to a new backend, "it looks the same in the browser" is
not proof. Real responses depend on who asks (roles, "sees only own records", several branches), on
the tenant, on what is remembered in the session, and on dozens of input edge cases. A field that
silently turns from `null` into `0`, a missing record in one rare branch, a list in another order —
these are the bugs a rewrite introduces, and they are invisible until a customer finds them.

parity turns that check into a repeatable test:

- **Same request, both backends, every identity.** Each case runs for every profile (cookie jar +
  host), against the baseline and the candidate.
- **Semantic comparison, not text diff.** Key order, `100` vs `100.0`, `"А"` vs `"А"` and `\/` vs
  `/` are not differences. `null` vs `0`, `"1"` vs `1`, a missing key or an extra array item are.
- **Precise output.** Each difference is reported with its path:
  `$.doctors[1].appointments[1].appointment.appointment_date: "…08:00" != "…13:30"`.
- **Known differences.** If the baseline has a bug the new code deliberately fixes, record it once
  with a reason; it is reported but does not fail the run.
- **Fallback visibility.** With [laravel-go-bridge](https://github.com/dubovkar/laravel-go-bridge)
  the candidate tells which side answered (`X-Backend`); parity counts how many requests the new
  backend really served and how many it handed back to PHP.
- **Proves who answered, not only what.** A response identical to PHP's passes even when PHP served
  it — e.g. the bridge fell back silently. Set `expect_backend` (per run, case or variant) and the
  request fails unless the expected side answered: `go` for a migrated route, `php` for a deliberate
  fallback.
- **CI gate.** Exit code 1 on any unexpected difference.

It was built while migrating a production multi-tenant SaaS from Laravel PHP to Laravel Go: three
endpoints, more than a thousand request variants, and the only difference it found was a real bug in
the PHP original.

## How the three fit together

| Package | Role |
|---|---|
| [laravel-go-bridge](https://github.com/dubovkar/laravel-go-bridge) | Runs **Laravel Go** next to your Laravel PHP app: reads the PHP session, serves the routes you moved, hands everything else (and every case it does not support yet) back to PHP. |
| [laravel-rust-bridge](https://github.com/dubovkar/laravel-rust-bridge) | The same for **Laravel Rust**. |
| [laravel-parity](https://github.com/dubovkar/laravel-parity) | Proves a moved route answers **exactly like the PHP original** before you switch, and keeps proving it in CI. Works with either bridge (or any backend). |

```
                    ┌─► /api/heavy-route ─► Laravel Go / Rust service ──(fallback)──┐
browser / mobile ─► nginx                    (laravel-go-bridge or                   │
                    │                         laravel-rust-bridge)                   ▼
                    └─► everything else ───────────────────────────────────────► Laravel PHP

laravel-parity:  same requests, several users ─► PHP and Go/Rust ─► semantic JSON diff ─► CI
```

The workflow:

1. **Pick** a slow route (APM, slow logs, Telescope/Pulse).
2. **Port** it to Go or Rust behind the bridge — same URL, same JSON; unsupported cases fall back to PHP.
3. **Prove** it with laravel-parity: the same requests as different users against both backends, zero
   unexpected differences.
4. **Switch** the route (nginx or the bridge's route list) and watch the `X-Backend` header — parity
   reports how many requests the new code served and how many it handed back to PHP.
5. **Stop or continue.** Keep only the heavy routes on Go/Rust, or repeat route by route until PHP is
   gone. Rolling a route back is one line.

## Install

```sh
go install github.com/dubovkar/laravel-parity/cmd/parity@latest
```

Requires Go 1.22+ to build. The backends can be written in anything.

## Usage

1. Log in once per profile and save the cookies (`curl -c jars/owner.txt ...`, or any way your app
   allows — the jar is the standard Netscape format).
2. Describe the run in `parity.json`:

```json
{
  "baseline":  { "url": "http://127.0.0.1:8000" },
  "candidate": { "url": "http://127.0.0.1:8080" },
  "headers": { "Accept": "application/json" },
  "backend_header": "X-Backend",
  "expect_backend": "go",
  "profiles": [
    { "name": "owner",  "host": "acme.localhost", "cookie_jar": "jars/owner.txt" },
    { "name": "doctor", "host": "acme.localhost", "cookie_jar": "jars/doctor.txt" }
  ],
  "compare": {
    "rewrites": [ { "pattern": "http://acme\\.localhost(:\\d+)?", "replace": "http://acme.localhost" } ],
    "ignore_paths": [ "$.generated_at" ]
  },
  "cases": [
    { "name": "patient search", "path": "/api/patients/search",
      "variants": ["q=an", "q=380", "q=0 an", "patient_id=42", "q="],
      "expect_backend_variants": { "patient_id=42": "php" } },
    { "name": "invoices", "path": "/api/invoices", "expect_backend": "php" }
  ],
  "known": [
    { "case": "patient search", "path": "$[*].legacy_field", "reason": "removed on purpose" }
  ]
}
```

3. Run it:

```sh
parity -config parity.json -report parity-report.json
```

```
ok    owner      patient search     GET /api/patients/search?q=an
FAIL  doctor     patient search     GET /api/patients/search?q=0 an  [200 vs 200]
      $[0].balance: "0.00" != 0

10 requests: 9 passed (0 with known differences), 1 failed
candidate answered by:
  go                                9
  php (fallback: session-write)     1
```

A complete example is in [`testdata/example.json`](testdata/example.json).

## Configuration reference

| Field | Meaning |
|---|---|
| `baseline.url`, `candidate.url` | Base URLs of the two backends. |
| `headers` | Headers sent with every request. |
| `profiles[]` | `name`, `host` (sent as `Host`, selects the tenant), `cookie_jar` and/or `cookies`, `headers`. |
| `cases[]` | `name`, `method` (default GET), `path`, `variants` (query strings), `body`, `profiles` (restrict), `compare` (per-case options). |
| `compare.ignore_paths` | Paths not compared; `*` matches any key or index. |
| `compare.unordered_paths` | Arrays compared as multisets. |
| `compare.rewrites` | Regex replacements applied to every string value on both sides. |
| `compare.epsilon` | Float tolerance (default exact). |
| `known[]` | Accepted differences: `case`, `variant` (substring of the query, limits the entry to those requests), `path` (`*` = one level, trailing `**` = any depth), `reason`. |
| `order` | `baseline-first` (default) or `candidate-first`. Baseline first lets the old app write session state the new one then reads. |
| `backend_header` | Response header naming the backend that answered (counted in the summary). |
| `expect_backend` | Backend every candidate response must come from, e.g. `go`; a request answered by another one fails. Overridden per case (`cases[].expect_backend`) and per variant (`cases[].expect_backend_variants`, keyed by the variant exactly as written; `""` for a case without variants). Compared by name — the text before ` (` — so `php` accepts `php (fallback: …)` and `go` accepts `go (fallback refused)`; write the full value, e.g. `php (fallback: unsupported filter)`, to require that exact reason. Needs `backend_header`. |
| `timeout` | Per-request timeout, e.g. `"30s"`. |

## For AI agents

Follow [AGENTS.md](AGENTS.md) (procedure, schema, decision table, rules); [llms.txt](llms.txt) is the
machine-readable index.

## Library use

```go
d, _ := parity.Compare(phpBody, goBody, parity.Options{IgnorePaths: []string{"$.today"}})
rep, _ := parity.Run(ctx, cfg)
```

## Tips from a real migration

- Cover identities, not only inputs: owner, restricted role, user with several branches/tenants.
- Run baseline first when the old app remembers choices in the session.
- Make write endpoints idempotent per run or use a throwaway tenant: HTTP writes are not rolled back.
- Respect rate limits of the old app (`throttle:120,1` will turn your run into 429s).

## License

MIT — see [LICENSE](LICENSE).
