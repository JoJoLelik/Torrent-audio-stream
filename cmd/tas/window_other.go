//go:build !windows

package main

// appBrowser: only on Windows is there a browser sure to be at hand; the
// page opens in the default browser elsewhere.
func appBrowser() string { return "" }

// focusWindow: there is no app window to bring back elsewhere.
func focusWindow(profile string) bool { return false }

// closeWindows: nor one to close.
func closeWindows(profile string) int { return 0 }
