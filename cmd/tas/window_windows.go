package main

import (
	"os"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// appBrowser is a browser that can show a page as an app window, without
// tabs or an address bar: Edge, which every Windows 10 and 11 has, or
// Chrome. "" when neither is installed.
func appBrowser() string {
	for _, exe := range []string{"msedge.exe", "chrome.exe"} {
		for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
			k, err := registry.OpenKey(root, `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\`+exe, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			v, _, err := k.GetStringValue("")
			k.Close()
			if p := strings.Trim(strings.TrimSpace(v), `"`); err == nil && p != "" {
				if _, err := os.Stat(p); err == nil {
					return p
				}
			}
		}
	}
	return ""
}

var (
	user32                  = windows.NewLazySystemDLL("user32.dll")
	procIsIconic            = user32.NewProc("IsIconic")
	procShowWindow          = user32.NewProc("ShowWindow")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procGetWindowTextLength = user32.NewProc("GetWindowTextLengthW")

	procPostMessage = user32.NewProc("PostMessageW")

	// One callback for every search: Windows keeps each one made for good.
	find struct {
		sync.Mutex
		profile string
		owners  map[uint32]bool // process: its command line has the profile
		found   windows.HWND
		all     bool           // go on after a find, gathering them in every
		every   []windows.HWND // with all
	}
	findCallback = windows.NewCallback(func(h windows.HWND, _ uintptr) uintptr {
		if !windows.IsWindowVisible(h) {
			return 1
		}
		if n, _, _ := procGetWindowTextLength.Call(uintptr(h)); n == 0 {
			return 1
		}
		var class [64]uint16
		n, _ := windows.GetClassName(h, &class[0], int32(len(class)))
		if windows.UTF16ToString(class[:n]) != "Chrome_WidgetWin_1" {
			return 1
		}
		var pid uint32
		windows.GetWindowThreadProcessId(h, &pid)
		ours, seen := find.owners[pid]
		if !seen {
			ours = onProfile(commandLine(pid), find.profile)
			find.owners[pid] = ours
		}
		if ours {
			find.found = h
			if find.all {
				find.every = append(find.every, h)
				return 1
			}
			return 0
		}
		return 1
	})
)

// focusWindow brings the app window open on the profile to the front,
// restored if minimized; false if there is none. The profile is ours
// alone, so a window of the browser process started on it is ours.
func focusWindow(profile string) bool {
	find.Lock()
	defer find.Unlock()
	find.profile, find.owners, find.found, find.all = profile, map[uint32]bool{}, 0, false
	windows.EnumWindows(findCallback, nil) // an error when the search stopped at a find
	h := find.found
	if h == 0 {
		return false
	}
	if iconic, _, _ := procIsIconic.Call(uintptr(h)); iconic != 0 {
		const swRestore = 9
		procShowWindow.Call(uintptr(h), swRestore)
	}
	procSetForegroundWindow.Call(uintptr(h))
	return true
}

// closeWindows closes the app windows open on the profile as their close
// button does; the browser, with no window left on the profile, exits.
// Other windows of the same browser are on other profiles: untouched.
func closeWindows(profile string) int {
	find.Lock()
	defer find.Unlock()
	find.profile, find.owners, find.found, find.all, find.every = profile, map[uint32]bool{}, 0, true, nil
	windows.EnumWindows(findCallback, nil)
	const wmClose = 0x0010
	for _, h := range find.every {
		procPostMessage.Call(uintptr(h), wmClose, 0, 0)
	}
	return len(find.every)
}

// commandLine is the command line of a process, "" if it cannot be read.
func commandLine(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]byte, 64<<10)
	var n uint32
	if err := windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation,
		unsafe.Pointer(&buf[0]), uint32(len(buf)), &n); err != nil {
		return ""
	}
	s := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0]))
	if s.Buffer == nil || s.Length == 0 {
		return ""
	}
	return windows.UTF16ToString(unsafe.Slice(s.Buffer, s.Length/2))
}
