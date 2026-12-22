package jellyfin

import "github.com/antresol-app/antresol/internal/auth"

func init() { auth.CheapHashingForTests() }
