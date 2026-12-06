//go:build linux

package supportreport

import (
	"os/exec"
	"path/filepath"
)

func Reveal(path string) error { return exec.Command("xdg-open", filepath.Dir(path)).Start() }
