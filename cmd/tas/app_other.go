//go:build !windows

package main

import (
	"fmt"
	"os"
)

// runApp is the program started without a command: the daemon in its
// terminal, the page in the browser.
func runApp() {
	if err := serve(nil, true); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		fmt.Fprintln(os.Stderr, "Press Enter to close.")
		_, _ = fmt.Scanln() // any key, or none, closes
		os.Exit(1)
	}
}
