package collect

import (
	"os"
	"path/filepath"
	"testing"
)

func executable(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/usr/bin/env bash\nexit 0\n"), mode); err != nil {
		t.Fatal(err)
	}
	return p
}
func TestResolveAgyPATHBeforeFallback(t *testing.T) {
	dir := t.TempDir()
	want := executable(t, dir, "agy", 0700)
	fallback := executable(t, t.TempDir(), "agy", 0700)
	t.Setenv("PATH", dir)
	got, err := findAgy("", []string{fallback})
	if err != nil || got != want {
		t.Fatalf("%q %v", got, err)
	}
}
func TestResolveAgyFallbackSkipsMissingAndNonExecutable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	nonexec := executable(t, t.TempDir(), "agy", 0600)
	want := executable(t, t.TempDir(), "agy", 0700)
	got, err := findAgy("", []string{"/missing/agy", nonexec, want})
	if err != nil || got != want {
		t.Fatalf("%q %v", got, err)
	}
}
func TestExplicitAgyNeverSilentlyFallsBack(t *testing.T) {
	dir := t.TempDir()
	executable(t, dir, "agy", 0700)
	t.Setenv("PATH", dir)
	explicit := executable(t, t.TempDir(), "custom-agy", 0700)
	got, err := findAgy(explicit, []string{})
	if err != nil || got != explicit {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := findAgy("/missing/custom-agy", []string{explicit}); err == nil {
		t.Fatal("explicit binary silently replaced")
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := findAgy("", []string{}); err == nil {
		t.Fatal("missing executable accepted")
	}
}
