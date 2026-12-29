package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A profile's name is measured in letters, and one too long says so, not
// «check the name and password».
func TestProfileNameLength(t *testing.T) {
	s, _ := newStores(t)
	ctx := context.Background()
	if _, err := s.CreateUser(ctx, NewUser{Name: strings.Repeat("я", 64)}); err != nil {
		t.Fatalf("64 Cyrillic letters: %v", err)
	}
	_, err := s.CreateUser(ctx, NewUser{Name: strings.Repeat("я", 65)})
	if !errors.Is(err, ErrNameTooLong) || !errors.Is(err, ErrInvalid) {
		t.Fatalf("65 letters: %v", err)
	}
}
