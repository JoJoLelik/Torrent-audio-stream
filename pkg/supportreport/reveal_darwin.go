//go:build darwin

package supportreport

import "os/exec"

func Reveal(path string) error { return exec.Command("open", "-R", path).Start() }
