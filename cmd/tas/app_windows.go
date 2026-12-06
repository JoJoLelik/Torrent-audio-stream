package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"fyne.io/systray"
	"golang.org/x/sys/windows"

	"torrent-audio-stream/internal/version"
)

var quitOnce sync.Once

func stopDaemon() { quitOnce.Do(func() { close(quit) }) }

// showUI opens the running daemon's page: in its app window or, with
// tab, in the default browser.
// closeAppWindow closes the program's app window, if one is open.
func closeAppWindow() {
	t := ui.Load()
	if t == nil {
		return
	}
	profile, err := filepath.Abs(filepath.Join(t.dataDir, "ui"))
	if err != nil {
		return
	}
	if n := closeWindows(profile); n > 0 {
		slog.Info("app window closed", "windows", n)
	}
}

func showUI(tab bool) {
	t := ui.Load()
	if t == nil {
		return
	}
	var err error
	if tab {
		err = openBrowser(t.base + "/")
	} else {
		err = openWindow(t.base+"/", t.dataDir)
	}
	if err != nil {
		slog.Warn("could not open the page", "err", err)
	}
}

// runApp is the program started with a double click: the daemon with an
// icon in the notification area and the page in an app window. The program
// has no console (built with -H windowsgui): the icon is how to get the
// window back and how to stop it.
func runApp() {
	errc := make(chan error, 1)
	systray.Run(func() {
		systray.SetIcon(trayIcon())
		systray.SetTooltip("tas " + version.Version)
		open := systray.AddMenuItem("Открыть", "")
		browser := systray.AddMenuItem("Открыть в браузере", "")
		systray.AddSeparator()
		exit := systray.AddMenuItem("Выход", "")
		systray.SetOnTapped(func() { showUI(false) })
		go func() {
			for {
				select {
				case <-open.ClickedCh:
					showUI(false)
				case <-browser.ClickedCh:
					showUI(true)
				case <-exit.ClickedCh:
					// The window goes at once, so that the exit is seen; the
					// daemon may take a few seconds to stop.
					systray.SetTooltip("tas " + version.Version + " — остановка…")
					exit.Disable()
					closeAppWindow()
					stopDaemon()
				}
			}
		}()
		go func() {
			// A second start only opens the window of the running one and
			// is over at once, its icon with it.
			errc <- serve(nil, true)
			systray.Quit()
		}()
	}, nil)
	if err := <-errc; err != nil {
		text, _ := windows.UTF16PtrFromString("tas не запустился:\n\n" + err.Error())
		title, _ := windows.UTF16PtrFromString("tas")
		windows.MessageBox(0, text, title, windows.MB_OK|windows.MB_ICONERROR)
		os.Exit(1)
	}
}
