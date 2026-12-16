// Package shell owns the CircleFlix process lifecycle around the HTTP
// server: command-line modes, single-instance enforcement, loopback
// health classification, bind diagnostics, rotating logs, browser
// opening, and the Windows tray. It mirrors the Python frozen shell
// (packaging/windows/circleflix_app.py) so installed and portable
// layouts behave the same after the Go cutover.
//
// Platform-specific pieces live behind build tags:
//   - single-instance: named mutex on Windows, advisory lock file
//     elsewhere (singleinstance_windows.go / singleinstance_other.go)
//   - tray: getlantern/systray on Windows, unavailable elsewhere
//     (tray_windows.go / tray_other.go)
//   - default-handler opening: ShellExecute on Windows, xdg-open/open
//     elsewhere (open_windows.go / open_other.go)
package shell
