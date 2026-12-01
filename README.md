# gh-radar

A terminal dashboard for AI code-review agents — [GitHub Copilot code review](https://docs.github.com/en/copilot/how-tos/copilot-on-github/use-copilot-agents/copilot-code-review) and [CodeRabbit](https://coderabbit.ai) — on your open pull requests. It watches the repos you configure and chimes when a review lands, so you don't have to keep refreshing the browser to check whether feedback is back.

```
 gh-radar  copilot spend (24hr): 12 reviews ≈ 156 req
 REPO             #     TITLE                        COPILOT              CODERABBIT
────────────────────────────────────────────────────────────────────────────────────
 repo            #300   Add DTC decoder              3 new · 7 open       ✓ clean
 repo            #298   Fix flaky migration          …working             clean (stale)
 api              #87   Tighten auth flow            ✓ clean              ⚠stalled
────────────────────────────────────────────────────────────────────────────────────
 6 open PRs · updated 14:32:07
 q quit · j/k move · enter open · c copilot · r refresh · x clear · R repos
```

## Reading a row

Freshness is commit-relative — "new" means feedback that arrived *after* your latest push. Per agent:

- **N new** — comments on reviews since your last commit
- **· M open** — total unresolved review threads from that agent
- **✓ clean** — reviewed your latest commit, nothing to say
- **clean (stale)** — its last review was clean, but you've pushed since (no `✓` — it hasn't seen your latest commit)
- **M open** — unresolved threads; hasn't re-reviewed your latest commit
- **…queued / …working** — review requested / in progress
- **⚠stalled** — requested a while ago with nothing back

A `✓` always means "reviewed your current commit." State is derived from GitHub, so it clears itself when you push and survives restarts — there's no local read-tracking.

## Install

Requires [Go](https://go.dev) and the [gh CLI](https://cli.github.com), authenticated (`gh auth login`). gh-radar borrows gh's token once at startup and stores no credentials of its own. Desktop notifications are macOS-only; everywhere else a terminal bell sounds instead.

```sh
go build -o ~/.local/bin/gh-radar ./cmd/gh-radar
```

Any directory on your `PATH` works.

## Configure

Copy [`config.example.yml`](config.example.yml) to `~/.config/gh-radar/config.yml` and list your repos:

```yaml
repos:
  - your-login/your-repo
  - name: your-org/another-repo
    enabled: false      # kept in the file, not watched
```

Or press `R` in the app to pick from every repo your gh login can see and toggle repos on/off — changes are written straight back to the config file.

## Polling and API budget

`gh-radar` counts open pull requests before loading review details. More pages
mean slower polling. Each dashboard targets up to 25% of your hourly GitHub
GraphQL budget for automatic refresh. If a board would need more than 15 minutes
between polls (or your configured interval, if longer), the footer shows
**manual refresh only**. The app periodically rechecks the count and resumes
automatic refresh when the board fits again.

Press `r` to refresh on demand. Automatic and manual refreshes check the
reported budget against a 200-point reserve for `gh` and other tools. If a
refresh would breach the reserve, the footer shows when the budget resets.

## Keys

| Key | Action |
|---|---|
| `j`/`k`, arrows, wheel | move |
| `enter`/`o` | open the PR in the browser |
| `c` | request a Copilot review on the selected PR |
| `r` | refresh now |
| `x` | clear the notification list |
| `R` | repos screen |
| `q` | quit |

## License

MIT
