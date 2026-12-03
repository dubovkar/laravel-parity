# Design: laravel-parity

## Goal

Make "the new endpoint behaves exactly like the old one" a measurable, repeatable fact for every
endpoint moved off Laravel PHP, and keep it true in CI while both backends evolve.

## Model

```
profiles × cases × variants  ──►  baseline response ┐
                                  candidate response ┴──►  semantic diff ─► known? ─► result
```

- A **profile** is an identity: cookies (session) and `Host` (tenant). Many real differences only show
  up for a specific role or tenant, so cases are replayed per profile by default.
- A **case** is a request template with query **variants** — the cheap way to cover edge cases.
- Requests run **sequentially**, baseline first by default. Determinism matters more than speed here,
  and the baseline may write session state the candidate reads afterwards.

## Comparison rules

| Not a difference | Is a difference |
|---|---|
| object key order | missing / extra key |
| `100`, `100.0`, `1e2` | `100` vs `"100"` |
| `"А"` vs `"А"`, `\/` vs `/` | `null` vs `0` / `""` / `false` |
| values matching `ignore_paths` | different array length or item |
| arrays listed in `unordered_paths` with the same multiset | |
| strings equal after `rewrites` | |

Numbers are decoded as `json.Number` and compared as float64 (with optional epsilon), so large integer
IDs keep their exact text until compared. Non-JSON bodies are compared as text after rewrites.

Status codes must match exactly; a 401 vs 401 pair with identical bodies passes, which is how
unauthenticated profiles are tested.

## Known differences

Recorded per case and path, with a reason. They exist for one situation: the baseline is wrong and the
candidate is right. Each one should link to a fix in the baseline; the list should only shrink.

## Output

- Human summary on stdout, one line per request, differences indented under failures.
- Full JSON report (`-report`) for CI artifacts and dashboards.
- Exit codes: 0 ok, 1 differences, 2 configuration/transport error.

## Non-goals (0.1)

- Recording traffic from production (privacy: real patient data). Cases are written by hand or
  generated from route lists.
- Comparing write side effects in the database. Planned: optional SQL snapshot hooks before/after.
- Load testing — use a load tool; parity is about correctness.

## Roadmap

- Login helpers (form login / token endpoint) to refresh cookie jars automatically.
- Case generation from an OpenAPI document (with laravel-go-openapi).
- Parallel execution per profile with deterministic ordering inside a profile.
- HTML report.
