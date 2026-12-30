# muster

Every coding agent on your Mac in one place: what needs you, what is working and how far along it is, what finished, and how much of your Claude plan each one used. It runs in the terminal and as a website, from one program, on your own machine.

## Install

    sh install.sh

This copies `muster` onto your Mac, connects Claude Code, and starts muster at login. Then:

    muster          the board in your terminal
    muster web      the board in your browser
    muster demo     try it first with made-up agents, without connecting anything

Agents that are already open connect the next time you start or resume them. Plan usage appears after the next Claude Code reply. `muster check` shows what is connected.

`muster uninstall` puts your Claude Code settings back. A copy of the old settings is kept in `~/.muster/backups`.

## What install changes

- `~/.claude/settings.json`: adds hooks, wraps your status line (yours still shows), and allows muster's own tools.
- Claude Code's list of tool servers: adds `muster`.
- `~/Library/LaunchAgents/dev.muster.daemon.plist`: starts muster at login.
- Everything muster stores is in `~/.muster`.

## Messaging any chat

You don't have to open a chat to write to it. On the website, use the bar at the bottom of the Agents page: type `@` to choose who, or press Message beside an agent. In the terminal, press `@`; Tab fills in the name. From any other prompt:

    muster say "@fix-login @readme commit what you have"
    muster say "@working stop at the next safe point"

`@all` is every open agent and `@working` the busy ones. Commands such as `/compact` work too. An agent with a prompt open is skipped, and muster tells you, so a message never answers the prompt by accident.

## Light and dark

The website has Light, Dark and Auto at the bottom of the menu (under More on a phone). In the terminal, press `L` to switch.

## How the numbers work

**Progress.** `60%` came from the agent itself or its checklist. `~60%` is an estimate from how long your past tasks took. Agents are asked at the start of a session to report their progress, but some won't.

**Share of your plan.** Claude Code reports one total for your whole account, not per task. muster splits each rise between the tasks that were running, by how much they used, subagents included. Those shares are always estimates, marked `~`. The first reading after you install is the least exact, because muster can't tell what was used elsewhere before it.

**Dollars.** What the same work would cost on the API, for comparison. Your plan is a flat price, and muster never needs an API key. Everything it starts goes through your signed-in Claude Code and counts toward your plan.

## Reaching an agent

- In **tmux**, or started from muster: everything works, including the live screen.
- In a plain **Terminal or iTerm2** tab: approving and answering work. Messages are typed into the tab, for which macOS asks your permission once.
- In an **editor or desktop app**: approving and answering work. For messages, open the app.

## From your phone

Turn on "Reach it from my phone" in Settings, run `muster install` again to restart it, and open the link from `muster url` on your phone. It listens only on your Tailscale address, so both devices need Tailscale. You can also get notifications through ntfy or Discord. Those messages pass through their servers.

## Other tools

Codex is read from its own files. For Cursor, Grok or anything else:

    muster wrap -- grok "fix the tests"
    muster event -agent cursor -id 1 -state working -step "Editing" -progress 40

To add a tool to the New agent menu, put a file in `~/.muster/agents`, such as `mytool.json`:

    {"name": "mytool", "label": "My tool", "start": ["mytool", "{prompt}"], "process": "mytool"}

## Safety

- muster listens on this Mac only unless you turn on Tailscale access. Each request needs a secret kept in `~/.muster/token`.
- Any program that can read that file can approve prompts and start agents as you. Treat it like a password.
- Your token, settings and history stay in `~/.muster`, outside this repository. Git also ignores `.env` files here.
- Agents get tools to report progress and see who else is working. They have no tool to approve, stop or message anything.

## Build it yourself

    go build -o muster .
    go test ./...

## License

MIT. See [LICENSE](LICENSE).
