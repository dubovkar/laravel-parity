// Package parity proves that a ported endpoint behaves exactly like the
// original: it replays the same requests against a baseline backend (for
// example a Laravel PHP app) and a candidate (the Laravel Go port), as
// several users and tenants, and compares the JSON responses semantically.
//
// Use it from Go (Run, Compare) or through the parity command; see README.md.
package parity
