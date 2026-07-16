# gh-radar

A terminal radar for AI code-review agents on your pull requests.

If you use [GitHub Copilot code review](https://docs.github.com/en/copilot/how-tos/copilot-on-github/use-copilot-agents/copilot-code-review) and/or [CodeRabbit](https://coderabbit.ai), your review feedback arrives asynchronously — five, ten, fifteen minutes after you push. gh-radar watches every open PR across the repos you care about and chimes the moment a review lands, so you stop cycling through browser tabs asking "is it back yet? are these comments new?"

```
 gh-radar  6 open PRs
──────────────────────────────────────────────────────────────────────
 owner/repo#300  Add DTC decoder      copilot ●3 open fresh   coderabbit ✓clean
 owner/repo#298  Fix flaky migration  copilot …working        coderabbit ●1 open ↻
 owner/api#87    Tighten auth flow    copilot ✓clean          coderabbit ✓addressed
──────────────────────────────────────────────────────────────────────
 14:32:07  owner/repo#300: copilot review arrived — 3 comment(s)
 q quit · j/k move · enter open · c request copilot · r refresh
```

## What it shows, per PR and per agent

- **queued / working** — review requested (Copilot), or actively reviewing (CodeRabbit's commit status)
- **●N open** — N unresolved review threads authored by that agent
- **fresh** — a review arrived that you haven't looked at yet (clears automatically when you select the row)
- **↻** — a commit has landed since that agent's last review
- **✓addressed / ✓clean** — all its threads resolved / its latest review had zero comments

## How it watches (and what it costs: nothing)

gh-radar polls GitHub's Notifications API with conditional requests: one header-only request per minute, and a `304 Not Modified` response costs **zero API rate limit**. Only when GitHub says something moved does it re-fetch state for your PRs (GraphQL, a handful of requests). There is no server, no webhook, no subscription. The only thing that ever spends money is *you* pressing `c` to request a Copilot review — exactly as it would from the browser.

## Credentials

gh-radar has none. Authentication is borrowed per-request from the [gh CLI](https://cli.github.com) via [go-gh](https://github.com/cli/go-gh) — the same keyring-backed token `gh` itself uses. The config file holds repo names and preferences only; local state (`~/.local/state/gh-radar/`) holds acknowledgement timestamps only. Nothing secret is ever written to disk by this tool, and review content is never logged.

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
```

## Keys & mouse

| Key | Action |
|---|---|
| `j`/`k`, arrows, wheel | move (viewing a row acknowledges its fresh activity) |
| click | select + acknowledge a row |
| `enter`/`o` | open the PR in your browser |
| `c` | request a Copilot review on the selected PR |
| `r` | force refresh |
| `q` | quit |

## Status

Early scaffold. Roadmap: stalled-review detection (requested but never returned), per-PR Copilot spend counter, optional push latency via `gh webhook forward`, and an adapter that hands fresh comments to an agent session in [herdr](https://herdr.dev).

## License

MIT
