package store

import (
	"context"
	"regexp"
	"testing"
)

func TestDatabaseInfo(t *testing.T) {
	s, _ := testStore(t)
	v, size, err := s.DatabaseInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^\d+(\.\d+)?$`).MatchString(v) {
		t.Errorf("postgres version %q, want a bare number like 17.5", v)
	}
	if size <= 0 {
		t.Errorf("size %d", size)
	}
}
