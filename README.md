# gh-radar

A terminal radar for AI code-review agents on your pull requests.

If you use [GitHub Copilot code review](https://docs.github.com/en/copilot/how-tos/copilot-on-github/use-copilot-agents/copilot-code-review) and/or [CodeRabbit](https://coderabbit.ai), your review feedback arrives asynchronously — five, ten, fifteen minutes after you push. gh-radar watches every open PR across the repos you care about and chimes the moment a review lands, so you stop cycling through browser tabs asking "is it back yet? are these comments new?"

```
 gh-radar  copilot spend (24hr): 12 reviews ≈ 156 req
 REPO             #     TITLE                        COPILOT              CODERABBIT
────────────────────────────────────────────────────────────────────────────────────
 repo            #300   Add DTC decoder              3 new · 7 open       ✓ clean
 repo            #298   Fix flaky migration          …working             clean (stale)
 api              #87   Tighten auth flow            ✓ clean              ⚠stalled
────────────────────────────────────────────────────────────────────────────────────
 14:32:07  owner/repo#300: copilot review arrived — 3 comment(s)
 6 open PRs · updated 14:32:07
 q quit · j/k move · enter open · c request copilot · r refresh · R repos
 ⠋ refreshing
```

## The story each row tells

Freshness is **commit-relative**: "new" means feedback that arrived *after your latest push* — the comments you haven't answered with code yet. Per agent:

- **N new** — comments on reviews submitted since the PR's last commit (true fresh feedback)
- **· M open** — total unresolved review threads authored by that agent
- **✓ clean** — it reviewed your latest commit and explicitly had nothing to say (merge-ready)
- **✓0 new · M open** — it re-reviewed your latest commit with nothing new, but M threads remain open
- **M open** — M unresolved threads; it hasn't re-reviewed your latest commit (no `✓`)
- **clean (stale)** — its last review was clean, but you've pushed since; the all-clear stands but predates your latest commit (no `✓` — it hasn't seen HEAD)
- **idle** — reviewed an earlier commit that had comments (since resolved), hasn't re-reviewed your latest push; quiet
- **…queued / …working** — review requested / actively reviewing (CodeRabbit's commit status)
- **⚠stalled** — requested past the threshold with nothing back; likely errored, re-request

The `✓` prefix always means "reviewed your current commit"; its absence means the agent hasn't looked at your latest push yet.

Because freshness is derived from GitHub state, it clears itself when you push a fix and survives restarts — there is no local "mark as read" state.

## How it watches (and what it costs: nothing)

gh-radar polls GitHub's Notifications API with conditional requests: one header-only request per minute, and a `304 Not Modified` response costs **zero API rate limit**. Only when GitHub says something moved does it re-fetch state for your PRs (GraphQL, a handful of requests). There is no server, no webhook, no subscription. The only thing that ever spends money is *you* pressing `c` to request a Copilot review — exactly as it would from the browser.

## Credentials

gh-radar has none. Authentication is borrowed per-request from the [gh CLI](https://cli.github.com) via [go-gh](https://github.com/cli/go-gh) — the same keyring-backed token `gh` itself uses. The config file holds repo names and preferences only; the tool writes no other state to disk. Nothing secret is ever stored, and review content is never logged.

## Install

```sh
gh extension install ciaran-nolan/gh-radar
```

Or from source:

```sh
git clone https://github.com/ciaran-nolan/gh-radar && cd gh-radar
go build ./cmd/gh-radar
```

## Configure

Copy [`config.example.yml`](config.example.yml) to `~/.config/gh-radar/config.yml` and list your repos:

```yaml
repos:
  - your-login/your-repo
  - name: your-org/another-repo
    enabled: false          # kept in the file, not watched
```

## Keys & mouse

| Key | Action |
|---|---|
| `j`/`k`, arrows, wheel | move |
| click | select a row |
| `enter`/`o` | open the PR in your browser |
| `c` | request a Copilot review on the selected PR (spends Copilot quota) |
| `r` | force refresh (a spinner shows beneath the legend while it runs) |
| `x` | clear the notification list |
| `R` | repos screen: your configured repos plus **every repo your gh login can see** (100 most recently pushed, discovered automatically — no per-repo auth exists). Toggle configured repos on/off or select a discovered one to start tracking it; every change is saved straight back to the config file, comments preserved |
| `q` | quit |

## Status

Working early version. Roadmap: viewport scrolling for tall boards, optional push latency via `gh webhook forward`, and an adapter that hands fresh comments to an agent session in [herdr](https://herdr.dev).

## License

MIT
