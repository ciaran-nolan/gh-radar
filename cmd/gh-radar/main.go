// Command gh-radar is a terminal radar for AI code-review agents on your
// pull requests.
package main

import (
	"context"
	"fmt"
	"os"
	"sync"

	tea "charm.land/bubbletea/v2"

	"github.com/ciaran-nolan/gh-radar/internal/config"
	"github.com/ciaran-nolan/gh-radar/internal/ghapi"
	"github.com/ciaran-nolan/gh-radar/internal/notify"
	"github.com/ciaran-nolan/gh-radar/internal/state"
	"github.com/ciaran-nolan/gh-radar/internal/tui"
	"github.com/ciaran-nolan/gh-radar/internal/watch"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gh-radar:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		hint := "create a config file — see config.example.yml in the repo"
		if path, perr := config.Path(); perr == nil {
			hint = fmt.Sprintf("create %s — see config.example.yml in the repo", path)
		}
		return fmt.Errorf("%w\n\n%s", err, hint)
	}

	gh, err := ghapi.New()
	if err != nil {
		return err
	}

	watcher := watch.New(cfg, gh)
	notifier := notify.Notifier{Chime: cfg.Chime, Desktop: cfg.DesktopNotify}

	p := tea.NewProgram(tui.New(gh, watcher, cfg))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Run the watcher alongside the UI and wait for it during shutdown, so
	// the process never exits mid-fetch or mid-notification.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		watcher.Run(ctx, func(msg any) {
			// Ding for the moments that need a human: a review landed, or a
			// requested review stalled/errored. Everything else just flows
			// to the board.
			if ev, ok := msg.(watch.EventMsg); ok {
				switch ev.Event.(type) {
				case state.ReviewArrived, state.ReviewStalled, state.RequestVanished:
					notifier.Announce("gh-radar", ev.Event.String())
				}
			}
			p.Send(msg)
		})
	}()

	_, err = p.Run()
	cancel()
	wg.Wait()
	return err
}
