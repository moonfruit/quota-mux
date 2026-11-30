//go:build !darwin && !linux

package collect

import "os/exec"

// Other platforms retain CommandContext's direct-process cancellation.
func configureProcess(cmd *exec.Cmd) {}
