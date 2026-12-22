package auth

import (
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// CheapHashingForTests lowers password hashing to bcrypt's minimum cost for
// the test binary that calls it: at the real cost each profile a test makes
// takes about a tenth of a second, and a second under the race detector.
// Call it before any test runs (TestMain or init). Outside `go test` it
// panics.
func CheapHashingForTests() {
	if !testing.Testing() {
		panic("auth: CheapHashingForTests outside a test")
	}
	bcryptCost = bcrypt.MinCost
}
