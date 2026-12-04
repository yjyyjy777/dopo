package adb

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestEmbeddedAdbRunner(t *testing.T) {
	r, err := NewRunner("")
	if err != nil {
		t.Fatalf("NewRunner failed: %v", err)
	}
	if r.Path() == "" {
		t.Fatalf("expected non-empty adb path")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ver, err := r.Version(ctx)
	if err != nil {
		t.Fatalf("adb version failed: %v", err)
	}
	if !strings.Contains(ver, "Android Debug Bridge") {
		t.Fatalf("unexpected adb version output: %s", ver)
	}
}
