# laravel-parity — guide for AI agents

Proves that a route moved from Laravel PHP to another backend (Laravel Go, Laravel Rust, anything over
HTTP) answers exactly like the original: same requests, both backends, every user profile, semantic
JSON comparison, CI exit code.

## The three packages together

- [laravel-go-bridge](https://github.com/dubovkar/laravel-go-bridge) — Laravel Go next to Laravel PHP (shared session, fallback to PHP).
- [laravel-rust-bridge](https://github.com/dubovkar/laravel-rust-bridge) — the same for Laravel Rust.
- [laravel-parity](https://github.com/dubovkar/laravel-parity) — proves the moved route answers like PHP; CI gate.

Always in this order: port behind a bridge → prove with laravel-parity (zero unexpected differences)
→ switch the route → watch `X-Backend` for fallbacks → stop or move the next route.

## Use this tool when

- You ported one route (or a few heavy routes) of a Laravel PHP app and must show it behaves the same.
- You refactor a route in place and want a before/after regression check against a running copy.
- You need a CI gate that fails when the new backend drifts from the PHP behaviour.

## Do not use it when

- The responses are supposed to differ (new API version) — write normal tests instead.
- You need load testing — parity runs requests sequentially for determinism.
- You only have production traffic with real personal data — write cases by hand; never record it.

## Install

```sh
go install github.com/dubovkar/laravel-parity/cmd/parity@latest
```

## Procedure

1. **Start both backends** against the same database (or identical copies for write routes).
2. **Create one cookie jar per identity** by logging in through the PHP app, e.g.
   `curl -c jars/owner.txt -b jars/owner.txt -X POST https://php.local/login ...` (any way the app
   allows; Netscape format). Cover: an admin/owner, a restricted role ("sees only own records"), a user
   with several tenants/branches if the app has them. Add one profile without cookies for 401 checks.
3. **List the cases** from the PHP route code, not from guesses: every branch in the controller,
   service and FormRequest becomes at least one variant (empty input, invalid input, boundaries,
   each filter, each sort, pagination edges, ids of other tenants).
4. **Write `parity.json`** (schema below) and run `parity -config parity.json -report report.json`.
5. **Fix every FAIL in the new backend.** Only when the PHP behaviour is demonstrably a bug, add it to
   `known` with a reason, and tell the user.
6. **Commit `parity.json`** and run it in CI next to unit tests.

## Config schema

```json
{
  "baseline":  { "url": "http://127.0.0.1:8000" },
  "candidate": { "url": "http://127.0.0.1:8080" },
  "headers": { "Accept": "application/json" },
  "backend_header": "X-Backend",
  "expect_backend": "go",
  "order": "baseline-first",
  "timeout": "30s",
  "profiles": [
    { "name": "owner", "host": "acme.localhost", "cookie_jar": "jars/owner.txt" },
    { "name": "guest", "host": "acme.localhost" }
  ],
  "compare": {
    "ignore_paths": ["$.generated_at"],
    "unordered_paths": ["$.items[*].tags"],
    "rewrites": [{ "pattern": "http://acme\\.localhost(:\\d+)?", "replace": "http://acme.localhost" }],
    "epsilon": 0
  },
  "cases": [
    { "name": "search", "method": "GET", "path": "/api/patients/search",
      "variants": ["q=an", "q=", "q=0 an", "patient_id=42"], "profiles": ["owner", "guest"],
      "expect_backend_variants": { "patient_id=42": "php" } },
    { "name": "invoices", "path": "/api/invoices", "expect_backend": "php" }
  ],
  "known": [
    { "case": "search", "path": "$[*].legacy", "reason": "removed on purpose" }
  ]
}
```

## Decision table

| Situation | Do this |
|---|---|
| Ports differ in absolute URLs | `rewrites` on the host/port pattern. |
| Field legitimately differs (clock, random id) | `ignore_paths` with `*` for array items. |
| Array order is not part of the contract | `unordered_paths` — only if the PHP code does not sort it. |
| Float rounding differs at the last digit | `epsilon` (e.g. `1e-9`); never for money strings. |
| PHP remembers a choice in the session that the route reads | `"order": "baseline-first"` (default) so PHP writes it before the candidate reads. |
| Route writes data | Run each backend against its own copy of a throwaway tenant; compare responses and the changed rows; never point write cases at shared data. |
| PHP app rate-limits (429 in the report) | Lower the number of variants per minute, or run against an environment with the limit raised for the test user. |
| Candidate hands some requests back to PHP | Read the "candidate answered by" summary; a route is done when fallbacks are near zero. |
| Route is migrated and must stay on the new backend | `"expect_backend": "go"` (run or case). A silent fallback then fails CI even though the PHP response is identical. |
| Some requests are handed back to PHP on purpose | `expect_backend_variants` with `"php"` for exactly those variants (key = the variant as written); keep the rest expecting `go`. |
| Route is intentionally not migrated yet | `"expect_backend": "php"` on the case, so CI notices if it starts being served elsewhere. |
| PHP is wrong and the port is right | `known` entry with a reason + report it to the user. Scope it with `variant` (the exact request) and a path like `$.items[*].**`, never the whole case. |

## Rules

1. MUST cover several identities, not only inputs — most real differences are role- or tenant-specific.
2. MUST derive variants from the PHP code paths.
3. MUST treat every unexpected difference as a bug in the port until proven otherwise.
4. MUST NOT add `known` entries to make a run green without a written reason.
4a. MUST set `expect_backend` for every migrated route in CI — a matching response alone does not prove the new backend served it.
4b. MUST NOT change an expectation from `go` to `php` to make a run green; a new fallback is a bug in the port until explained.
5. MUST NOT run write cases against shared or production data.
6. MUST NOT commit cookie jars or real tokens.

## Reading the output

```
FAIL  doctor  search  GET /api/patients/search?q=0 an  [200 vs 200]
      $[0].balance: "0.00" != 0
```

`baseline != candidate` at a JSON path. Here the candidate returns a number where PHP returns a
decimal string — fix the candidate's type.

```
FAIL  owner   search  GET /api/patients/search?q=an  [200 vs 200]
      backend: expected go, got php (fallback: session-write)
```

The response matched, but PHP answered it: the new backend handed the request back. Fix the reason
shown in the header (here, the handler wrote the session) rather than the expectation.

Exit codes: 0 pass, 1 differences or unexpected backend, 2 config/transport error (including
`expect_backend` without `backend_header`, or an `expect_backend_variants` key that is not a variant).

## Related

- https://github.com/dubovkar/laravel-go-bridge — run Laravel PHP and Laravel Go side by side.
- https://github.com/dubovkar/laravel-rust-bridge — the same for Laravel Rust.
