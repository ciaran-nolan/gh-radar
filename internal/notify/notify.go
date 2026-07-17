// Package notify makes noise when a review lands: a terminal chime and,
// on macOS, a desktop notification. Notification text carries PR numbers
// and counts only — never review content.
package notify

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
)

type Notifier struct {
	Chime   bool
	Desktop bool
}

func (n Notifier) Announce(title, body string) {
	if n.Chime {
		n.chime()
	}
	if n.Desktop {
		n.desktop(title, body)
	}
}

func (n Notifier) chime() {
	if runtime.GOOS == "darwin" {
		cmd := exec.Command("afplay", "/System/Library/Sounds/Ping.aiff")
		if cmd.Start() == nil {
			go cmd.Wait() // reap the player instead of leaving a zombie each chime
			return
		}
	}
	// Terminal bell fallback; goes to the controlling terminal, not stdout,
	// so it doesn't corrupt the TUI frame.
	if tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0); err == nil {
		fmt.Fprint(tty, "\a")
		tty.Close()
	}
}

func (n Notifier) desktop(title, body string) {
	if runtime.GOOS != "darwin" {
		return
	}
	script := fmt.Sprintf("display notification %q with title %q", body, title)
	cmd := exec.Command("osascript", "-e", script)
	if cmd.Start() == nil {
		go cmd.Wait()
	}
}
