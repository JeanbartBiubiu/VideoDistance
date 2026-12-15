//go:build !windows

package desktop

import (
	"os/exec"
	"runtime"
)

func RunWindow(title, url string, width, height int, debug bool) error {
	return OpenInBrowser(url)
}

func OpenInBrowser(url string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", url).Start()
	default:
		return exec.Command("xdg-open", url).Start()
	}
}
