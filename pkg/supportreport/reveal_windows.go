//go:build windows

package supportreport

import (
	"os/exec"
	"path/filepath"
)

func Reveal(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	return exec.Command("explorer.exe", "/select,"+abs).Start()
}
