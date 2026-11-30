package collect

import (
	"os"
	"os/exec"
	"path/filepath"
)

func agyCandidates() []string {
	paths := []string{"/opt/homebrew/bin/agy", "/usr/local/bin/agy", "/usr/bin/agy"}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		paths = append(paths, filepath.Join(home, ".local", "bin", "agy"), filepath.Join(home, "bin", "agy"))
	}
	return paths
}

func findAgy(binary string, candidates []string) (string, error) {
	if binary != "" {
		if path, err := exec.LookPath(binary); err == nil {
			return path, nil
		}
		return "", ErrCommand
	}
	if path, err := exec.LookPath("agy"); err == nil {
		return path, nil
	}
	for _, candidate := range candidates {
		if !filepath.IsAbs(candidate) {
			continue
		}
		if path, err := exec.LookPath(candidate); err == nil {
			return path, nil
		}
	}
	return "", ErrCommand
}
