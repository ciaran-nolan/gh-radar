// gh-radar: a terminal radar for AI code-review agents on your pull requests.
package main

import (
	"context"
	"fmt"
	"os"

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
		path, _ := config.Path()
		return fmt.Errorf("%w\n\ncreate %s — see config.example.yml in the repo", err, path)
	}

	gh, err := ghapi.New()
	if err != nil {
		return err
	}
	acks, err := state.LoadAcks()
	if err != nil {
		return err
	}

	watcher := watch.New(cfg, gh)
	notifier := notify.Notifier{Chime: cfg.Chime, Desktop: cfg.DesktopNotify}

	p := tea.NewProgram(tui.New(gh, watcher, acks))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watcher.Run(ctx, func(msg any) {
		// A fresh review is the moment worth a ding; everything else
		// just flows to the board.
		if ev, ok := msg.(watch.EventMsg); ok {
			if arrived, ok := ev.Event.(state.ReviewArrived); ok {
				notifier.Announce("gh-radar", arrived.String())
			}
		}
		p.Send(msg)
	})

	_, err = p.Run()
	return err
}
