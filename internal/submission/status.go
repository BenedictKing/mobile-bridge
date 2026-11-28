// Package submission defines the shared submissions ledger contract.
package submission

// MaxBytes bounds a submitted message after the Team context and envelope are
// assembled. Persisted rows from older ledgers are still read without rewriting.
const MaxBytes = 100_000

const (
	Queued    = "queued"
	Unknown   = "unknown"
	Accepted  = "accepted"
	Failed    = "failed"
	Cancelled = "cancelled"
	Ignored   = "ignored"
)
