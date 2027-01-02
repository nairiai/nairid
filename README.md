# nairid

nairid is the agent daemon of the [Nairi platform](https://nairi.ai). It runs a coding agent (Claude Code, Codex or OpenCode) on your own machine and connects it to Nairi, so your team can give it work from Slack, Discord and the other places Nairi listens.

The full guide, with permission modes, several repositories and troubleshooting, is at [nairi.ai/docs/help/self-hosting](https://nairi.ai/docs/help/self-hosting).

## Supported coding agents

- **Claude Code**: Anthropic's CLI (default)
- **Codex**: OpenAI's CLI
- **OpenCode**: open-source CLI that works with models from many providers

## Supported systems

Each [release](https://github.com/nairiai/nairid/releases) has binaries for these systems, each with a `.sha256` file:

| System | x86_64 | ARM64 |
|---|---|---|
| macOS | yes | yes |
| Linux | yes | yes |
| Windows | yes | no |

## Installation

### Homebrew (recommended)

On macOS and Linux:

```bash
brew install presmihaylov/taps/nairid
```

To upgrade to the latest version:

```bash
brew upgrade presmihaylov/taps/nairid
```

### From source

You need Go 1.27:

```bash
git clone https://github.com/nairiai/nairid.git
cd nairid
make build
```

The binary is written to `bin/nairid`.

## Setup

You need:

- Git
- [GitHub CLI](https://cli.github.com/) (`gh`), for an agent that works in a repository
- The CLI of the coding agent you want to run, installed and logged in
- A [Nairi](https://nairi.ai) account

### 1. Log in to GitHub

nairid uses `gh` to check the login at startup and to look up a job's pull request. The agent uses it to open pull requests.

```bash
gh auth login
gh auth status
```

nairid fetches and pushes with plain `git`, so `git` must be able to push to the repository too. If you cloned over SSH, load your key first:

```bash
ssh-add ~/.ssh/id_rsa
```

You can log in with your own GitHub account, and pull requests are then opened in your name. For a team, a separate bot account is better: its pull requests are easy to tell apart, and you can limit its access on its own.

### 2. Clone the repository

The agent creates branches, commits, pushes and opens pull requests on its own. Give it a separate clone, not the one you work in.

```bash
git clone https://github.com/your-org/your-repo.git ~/nairid-workdirs/your-repo
cd ~/nairid-workdirs/your-repo
```

### 3. Get an API key

Open the [Self-host page](https://app.nairi.ai/self-host) in Nairi, click **Add agent** and copy the key. It is shown once. The dialog also shows the agent's ID, which you need only for [an agent without a repository](#without-a-repository).

### 4. Start nairid

```bash
export NAIRI_API_KEY="your-api-key"
nairid
```

This starts Claude Code in [secure mode](#permission-modes), in the repository of the current directory.

## Command-line options

```
nairid [OPTIONS]

  --agent=[claude|codex|opencode]   Coding agent to run (default: claude)
  --claude-bypass-permissions       Run every tool call without approval (sandbox only).
                                    Also applies to Codex, and is required for OpenCode
  --model=MODEL                     Model to use (see below)
  --repo=PATH                       Path to a git repository. Can be given up to 5 times
  -v, --version                     Show the version
  -h, --help                        Show help
```

### Repositories

Without `--repo`, nairid works in the current directory if that is the top folder of a git repository.

For an agent with several repositories, give `--repo` once for each, up to 5:

```bash
nairid --repo ~/nairid-workdirs/api --repo ~/nairid-workdirs/web
```

The first is the home repository. All of them must be on github.com and have the same owner. nairid does not clone them for you. See [Several repositories](https://nairi.ai/docs/help/self-hosting#several-repositories) for the rules and for what nairid cleans up in each folder.

### Without a repository

If you start nairid outside a git repository and without `--repo`, it does no git work of its own. Set `NAIRI_AGENT_ID` to the agent's ID, because there is no repository to name the instance after:

```bash
export NAIRI_AGENT_ID="your-agent-id"
nairid
```

### Several agents on one machine

One nairid runs one agent. To run several agents on the same machine, isolate them from each other: give each its own container or virtual machine, or use a sandbox service such as [Shard](https://useshards.com).

nairid writes an agent's rules, MCP servers, skills and memory to fixed places in the home folder, such as `~/.claude`, `~/.codex` and `~/.nairi/memory`. Agents that share a home folder overwrite each other's setup, and only the first one gets memory. A different `NAIRI_AGENT_ID` for each does not prevent this, because it separates only their state, logs and worktrees.

### Agents and models

```bash
# Claude Code: sonnet, haiku, opus or a full model name (default: the CLI's own default)
nairid --agent claude --model haiku

# Codex: any model string (default: gpt-6.1-sol)
nairid --agent codex --model gpt-6.1-sol

# OpenCode: provider/model (default: opencode/claude-sonnet-5-5)
nairid --agent opencode --claude-bypass-permissions --model opencode/claude-sonnet-5-5
```

## Permission modes

### Secure mode (default)

- Claude Code runs in its `acceptEdits` mode. It edits files without asking. Other tool calls, such as shell commands, run only if your Claude Code settings allow them, because nobody is at the terminal to approve them.
- Codex runs in its `workspace-write` sandbox.
- OpenCode does not support this mode. nairid stops at startup if the flag below is missing.

In secure mode the agent cannot push or open a pull request itself. nairid pushes its work to the job's branch and says so in the thread. To let the agent open pull requests, see [Allow pull requests in secure mode](https://nairi.ai/docs/help/secure-mode-pull-requests).

Use secure mode when you run nairid on your own computer.

### Bypass mode

With `--claude-bypass-permissions`, the agent runs every tool call without asking, and Codex runs without its sandbox.

**Anyone who can message the agent from your Slack workspace or Discord server can then run any command on the machine with your user's privileges.** Use this mode only in an isolated environment, such as a Docker container or a separate server.

## Environment variables

Only `NAIRI_API_KEY` is always required. You can also put the variables in a `.env` file in the config folder. nairid reads that file again every minute.

| Variable | Default | Description |
|---|---|---|
| `NAIRI_API_KEY` | none | The agent's API key. |
| `NAIRI_AGENT_ID` | from the repository's remote URL | Names this instance and keeps its state, logs and worktrees apart from others. Required without a repository. Two instances with the same name cannot run at once. |
| `NAIRI_WS_API_URL` | `https://api.nairi.ai/socketio/` | Address of the Nairi backend. Change it if your company runs Nairi on its own servers. |
| `NAIRI_CONFIG_DIR` | `~/.config/nairid` | Config folder, with the state and logs. |
| `MAX_CONCURRENCY` | `1` | How many jobs run at the same time. Above 1, each job works in a git worktree of its own. |
| `WORKTREE_POOL_SIZE` | value of `MAX_CONCURRENCY` | How many worktrees nairid prepares in advance. |
| `NAIRID_JOB_IDLE_TIME` | `25h` | How long a job may be inactive before nairid closes it and removes its worktree. At least `1m`. A later message still continues the job. |
| `NAIRI_MAX_SESSION_MS` | `3600000` (1 hour) | Longest time one run of the agent CLI may take, in milliseconds, before nairid stops it. Invalid values and values of 0 or less are ignored. See [Session timeout](#session-timeout). |
| `NAIRI_LOG_FILES` | `true` | Set to `false` where stdout is collected, such as in a Kubernetes pod. nairid then writes no log files and removes the ones left from before. |
| `NAIRI_SHUTDOWN_DRAIN_MS` | `25000` (25 seconds) | How long nairid waits for running turns when it is told to stop. See [Stopping nairid](#stopping-nairid). |

The older names `EKSEC_API_KEY`, `EKSEC_AGENT_ID`, `EKSEC_WS_API_URL`, `EKSEC_CONFIG_DIR` and `EKSEC_MAX_SESSION_MS` still work.

If nairid runs in a container, put its home folder on a persistent volume. The state file, worktrees (`~/.nairi_worktrees`) and job folders (`~/.nairi_jobs`) are there, and without them nairid cannot continue its jobs after a restart.

### Session timeout

The **Session timeout** in an agent's Advanced settings in the Nairi dashboard overrides `NAIRI_MAX_SESSION_MS` for that agent's jobs. It applies to each turn and is kept between 10 minutes and 24 hours. A changed value is used from the next message in a thread. If the agent has no value of its own, `NAIRI_MAX_SESSION_MS` applies.

When a run reaches the timeout, nairid posts "nairid stopped this run after it hit the <timeout> session timeout" to the thread. It commits the unfinished work to the job's branch as `WIP: turn stopped`. After you raise the timeout, a reply in the thread resumes the same session.

### Stopping nairid

On SIGTERM or SIGINT, nairid starts no new turn and waits up to `NAIRI_SHUTDOWN_DRAIN_MS` for running turns to finish. It then sends SIGTERM to the agent CLIs that are still running, and SIGKILL 2 seconds later. Their jobs stay in progress and their messages are not acknowledged, so the next start runs them again. With `0`, the CLIs are stopped at once. A second signal ends the wait early.

Give nairid about 5 seconds more than this to stop. Docker waits only 10 seconds by default, so use `--stop-timeout 30`.

## Logs and clean-up

nairid logs to stdout and to files:

- The daemon log is in `~/.config/nairid/instances/<namespace>/logs/`, with a new file every 10 MB.
- The raw output of each agent CLI is in `~/.config/nairid/logs/`, in files named `<cli>-session-*.log`. All instances share this folder.

The daemon log names the job and the message size, and leaves out the prompt. When a CLI call fails, the error line includes the CLI's output for that turn: the agent's messages, the commands it ran and what they returned.

Log files are kept for 7 days. Older daemon logs are removed when a new daemon log file is started. Older session logs of the current CLI are removed at startup and then every hour. With `NAIRI_LOG_FILES=false`, the session logs of other instances that share the folder are removed too.

nairid closes a job after `NAIRID_JOB_IDLE_TIME` without a message and then removes its worktree. A later message in the same thread still continues the job: nairid makes the worktree again at the same path, on the job's branch, and resumes the saved session. When the branch is gone, the job gets a new one. When the session is gone, a new session starts with the thread's history if Nairi sent it. The agent is told what was replaced. Uncommitted files are not brought back.

Every hour nairid also removes what ended jobs left behind: their outbound attachment folders and, for Claude Code, the saved sessions of jobs inactive for more than 30 days. It keeps a folder that changed in the last 2 hours, and the attachment folder of a job that another instance with the same config folder holds. If nairid started without its state file (it logs that the file was set aside), this clean-up waits until the set-aside file is removed.

## Development

```bash
make build          # build bin/nairid for this machine
make clean          # remove build output
make test           # run all tests
make test-verbose   # run all tests with verbose output
make lint           # run golangci-lint
make lint-fix       # run golangci-lint and fix what it can
```

## Contributing

Contributions are welcome. Fork the repository and open a pull request.

## License

MIT. See [LICENSE](LICENSE).

## Support

Write to support@nairi.ai.
