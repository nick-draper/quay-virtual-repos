// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const (
	cfgA = `{"upstream":"https://q","virtualRepos":{"ops":["a"]}}`
	cfgB = `{"upstream":"https://q","virtualRepos":{"ops":["b"]}}` // same size as cfgA
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func first(s *Store) string { return s.Get().VirtualRepos["ops"][0] }

func TestStoreReloadOutcomes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	write(t, path, cfgA)
	var loads, failures int
	s, err := NewStore(path, quiet(), func(ok bool) {
		loads++
		if !ok {
			failures++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if first(s) != "a" || loads != 1 {
		t.Fatalf("first load: org %q, loads %d", first(s), loads)
	}

	// Unchanged content: nothing is parsed again.
	if err := s.Reload(false); err != nil || loads != 1 {
		t.Fatalf("unchanged: err %v, loads %d", err, loads)
	}
	// Force parses again even when nothing changed.
	if err := s.Reload(true); err != nil || loads != 2 {
		t.Fatalf("forced: err %v, loads %d", err, loads)
	}

	// Same size and same modification time, different content. A check on
	// mtime and size would miss this.
	fi, _ := os.Stat(path)
	write(t, path, cfgB)
	os.Chtimes(path, fi.ModTime(), fi.ModTime())
	if err := s.Reload(false); err != nil {
		t.Fatal(err)
	}
	if first(s) != "b" {
		t.Fatalf("same-size edit was missed: still %q", first(s))
	}

	// A bad file is an error once; the last good config stays active.
	write(t, path, `{"upstream":`)
	if err := s.Reload(false); err == nil {
		t.Fatal("bad file: want an error")
	}
	if first(s) != "b" || failures != 1 {
		t.Fatalf("after bad file: org %q, failures %d", first(s), failures)
	}
	if err := s.Reload(false); err != nil || failures != 1 {
		t.Fatalf("same bad file again: err %v, failures %d (want it reported once)", err, failures)
	}

	// Fixing the file recovers.
	write(t, path, cfgA)
	if err := s.Reload(false); err != nil || first(s) != "a" {
		t.Fatalf("after fix: err %v, org %q", err, first(s))
	}

	// A file that vanished is an error and keeps the config.
	os.Remove(path)
	if err := s.Reload(false); err == nil {
		t.Fatal("missing file: want an error")
	}
	if first(s) != "a" {
		t.Fatalf("after missing file: org %q", first(s))
	}
}

func TestNewStoreFailsOnBadFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := NewStore(filepath.Join(dir, "missing.json"), quiet(), nil); err == nil {
		t.Fatal("missing file: want an error")
	}
	bad := filepath.Join(dir, "bad.json")
	write(t, bad, `{}`)
	if _, err := NewStore(bad, quiet(), nil); err == nil {
		t.Fatal("invalid config: want an error")
	}
}

func TestStoreWatchAppliesEditsAndStops(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	write(t, path, cfgA)
	s, err := NewStore(path, quiet(), nil)
	if err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { s.Watch(10*time.Millisecond, stop); close(done) }()

	write(t, path, `{"upstream":`) // a bad edit must not stop the watch
	time.Sleep(50 * time.Millisecond)
	write(t, path, cfgB)
	deadline := time.Now().Add(5 * time.Second)
	for first(s) != "b" {
		if time.Now().After(deadline) {
			t.Fatal("watch did not apply the edit")
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(stop)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not stop")
	}
}

// A file that cannot be read is counted and reported once, like a file that
// cannot be parsed, so the reload-failure alert can fire for it.
func TestStoreCountsAnUnreadableFileOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	good := []byte(`{"upstream":"https://q","virtualRepos":{"ops":["a"]}}`)
	if err := os.WriteFile(path, good, 0o644); err != nil {
		t.Fatal(err)
	}
	var okN, failN int
	s, err := NewStore(path, quiet(), func(ok bool) {
		if ok {
			okN++
		} else {
			failN++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := s.Reload(false); err == nil {
		t.Fatal("the first poll after the file went away must report it")
	}
	for i := 0; i < 3; i++ {
		if err := s.Reload(false); err != nil {
			t.Fatalf("a later poll must stay quiet, got %v", err)
		}
	}
	if failN != 1 {
		t.Fatalf("want one counted failure, got %d", failN)
	}
	if s.Get() == nil || s.Get().Upstream != "https://q" {
		t.Fatal("the last good config must stay active")
	}
	// The same file comes back: nothing to load, and a later loss is
	// reported again.
	if err := os.WriteFile(path, good, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.Reload(false); err != nil {
		t.Fatal(err)
	}
	os.Remove(path)
	if err := s.Reload(false); err == nil || failN != 2 {
		t.Fatalf("a second loss must be reported again: err %v, failures %d", err, failN)
	}
}
