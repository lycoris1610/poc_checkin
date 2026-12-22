package storage

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidKey(t *testing.T) {
	for key, want := range map[string]bool{
		"checkins/2026/12/a/b.jpg": true,
		"a.jpg":                    true,
		"":                         false,
		"/abs/a.jpg":               false,
		"../a.jpg":                 false,
		"a/../../b.jpg":            false,
		"a//b.jpg":                 false,
		"a/./b.jpg":                false,
		"a/b/":                     false,
		`a\b.jpg`:                  false,
	} {
		if got := ValidKey(key); got != want {
			t.Errorf("ValidKey(%q) = %v, want %v", key, got, want)
		}
	}
}

func TestLocalPutOpen(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	l, err := NewLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	key := "checkins/2026/12/c1/p1.jpg"
	if err := l.Put(ctx, key, strings.NewReader("hello"), 5, "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	rc, err := l.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "hello" {
		t.Fatalf("got %q", b)
	}

	// A short write leaves nothing behind, and the old object stays.
	if err := l.Put(ctx, key, strings.NewReader("xy"), 5, "image/jpeg"); err == nil {
		t.Fatal("want an error for a size mismatch")
	}
	rc, _ = l.Open(ctx, key)
	b, _ = io.ReadAll(rc)
	rc.Close()
	if string(b) != "hello" {
		t.Fatalf("object changed after a failed put: %q", b)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "checkins/2026/12/c1"))
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}

	if _, err := l.Open(ctx, "checkins/missing.jpg"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: got %v", err)
	}
	if err := l.Put(ctx, "../escape.jpg", strings.NewReader("x"), 1, ""); err == nil {
		t.Fatal("want an error for a key outside the root")
	}
	if _, err := l.URL(ctx, key, 0); !errors.Is(err, ErrNoURL) {
		t.Fatalf("URL: got %v", err)
	}
}
