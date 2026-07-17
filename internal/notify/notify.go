// Package notify makes noise when a review lands: a desktop notification on
// macOS, and a terminal chime (afplay on macOS, a bell written to the
// controlling terminal elsewhere). Everything here is best-effort — a failed
// notification falls back to the bell or fails silently, never blocking the
// watcher. Notification text carries PR numbers and counts only — never
// review content.
package notify

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"time"
)

// notifyTimeout bounds how long a helper process may run before it is
// killed, so a wedged child can't leak a goroutine for the life of the app.
const notifyTimeout = 10 * time.Second

// pingSound is a stock macOS alert sound.
const pingSound = "/System/Library/Sounds/Ping.aiff"

// Notifier announces review events through the channels switched on in the
// config. The zero value (both flags false) is silent. Notifier is
// immutable, so it can be shared across goroutines as-is.
type Notifier struct {
	Chime   bool // play a sound on each announcement
	Desktop bool // post a macOS desktop notification
}

// Announce fires the configured notifications. It never blocks for long and
// never reports failure: notification is best-effort by design.
func (n Notifier) Announce(title, body string) {
	if n.Chime {
		chime()
	}
	if n.Desktop && !desktop(title, body) && !n.Chime {
		ringBell() // the desktop path failed and no chime sounded either
	}
}

// chime plays the system sound on macOS, falling back to the terminal bell.
func chime() {
	if runtime.GOOS == "darwin" {
		if spawn("/usr/bin/afplay", pingSound) {
			return
		}
	}
	ringBell()
}

// desktop posts a macOS notification, reporting whether it was dispatched
// (on other platforms there is nothing to dispatch, which counts as done).
func desktop(title, body string) bool {
	if runtime.GOOS != "darwin" {
		return true
	}
	return spawn("/usr/bin/osascript", "-e", notificationScript(title, body))
}

// notificationScript builds the AppleScript for one notification. %q quotes
// Go string literals, which is exactly AppleScript's escaping for the two
// characters its string literals define (\" and \\), so a hostile title
// can't break out of the literal.
func notificationScript(title, body string) string {
	return fmt.Sprintf("display notification %q with title %q", body, title)
}

// ringBell writes BEL to the controlling terminal — not stdout — so it can't
// corrupt the TUI frame. A silent no-op where there's no /dev/tty (Windows).
func ringBell() {
	if tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0); err == nil {
		_, _ = fmt.Fprint(tty, "\a")
		_ = tty.Close()
	}
}

// spawn starts a fire-and-forget helper process, reaping it in the
// background so it can't zombie and bounding it with a timeout so a wedged
// child can't live forever. It reports whether the process started.
func spawn(name string, args ...string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	// #nosec G204 -- name is a constant absolute path; args are constants or %q-escaped; no shell is involved
	cmd := exec.CommandContext(ctx, name, args...)
	if err := cmd.Start(); err != nil {
		cancel()
		return false
	}
	go func() {
		_ = cmd.Wait()
		cancel()
	}()
	return true
}
