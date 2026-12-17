# nairid

The Nairi daemon - runs your AI coding agents and connects them to the [Nairi platform](https://nairi.ai). nairid bridges AI assistants (Claude Code, Cursor, Codex, OpenCode) with team collaboration platforms like Slack and Discord.

### Supported AI Assistants

- **Claude Code**: Anthropic's official CLI tool for software engineering (default)
- **Cursor**: Popular AI-powered code editor integration
- **Codex**: OpenAI's coding assistant with model selection
- **OpenCode**: Open-source AI coding agent with multi-provider model support

### Supported Platforms

nairid runs on **macOS**, **Linux**, and **Windows** with native binaries for both Intel and ARM architectures.

## Installation

### Via Homebrew (Recommended)

```bash
brew install presmihaylov/taps/nairid
```

To upgrade to the latest version:
```bash
brew upgrade presmihaylov/taps/nairid
```

### From Source
You will need to have Go 1.24 installed:
```bash
git clone https://github.com/nairiai/nairid.git
cd nairid
make build
```

The compiled binary will be available at `bin/nairid`.

## Usage

### Prerequisites

- Git
- GitHub CLI (`gh`) - [Install here](https://cli.github.com/). A repository on gitlab.com does not need it: see [GitLab Repositories](#gitlab-repositories)
- Nairi account (sign up [here](https://nairi.ai))

### Basic Usage

#### Repository Setup

**Important**: nairid will autonomously create branches, make changes, and create pull requests. To avoid conflicts with your main development workflow, it's **strongly recommended** to clone your repository separately for nairid use.

#### Prerequisites Setup

Before running nairid, ensure you have:

1. **GitHub CLI Authentication**: nairid uses the GitHub CLI to create pull requests
   ```bash
   # Login to GitHub
   gh auth login
   
   # Verify authentication
   gh auth status
   ```

2. **Repository Access**: If using SSH, ensure your key is loaded
   ```bash
   ssh-add ~/.ssh/id_rsa
   ```

#### GitHub Account Options

You can use nairid with:
- **Your personal GitHub account**: nairid will create PRs on your behalf
- **Dedicated bot account**: Create a separate GitHub account for nairid to use (recommended for teams)

#### GitLab Repositories

nairid also works in a repository on gitlab.com, cloned with an https or an SSH address. There it does not need the GitHub CLI. Install the GitLab CLI (`glab`) and log in once:

```bash
# Login to GitLab
glab auth login

# Verify authentication
glab auth status --hostname gitlab.com
```

The agent then opens its merge request with `glab`. Without `glab`, or when it is not logged in, nairid still starts and says so in its log. The agent then opens the merge request with git push options, and the Slack thread shows no link to it.

#### Environment Setup

nairid requires the following environment variables:

```bash
# Required: API key from your Nairi organization
export NAIRI_API_KEY=your_api_key_here

# Alternative (backwards compatible):
# export EKSEC_API_KEY=your_api_key_here
```

You can generate an API key from the Nairi dashboard.

#### Optional Environment Variables

| Variable | Default | Description |
|---|---|---|
| `NAIRI_MAX_SESSION_MS` | `3600000` (1 hour) | Maximum duration (in milliseconds) of a single agent CLI invocation before nairid kills the process. Bump this when running long single-turn tasks; the underlying CLI keeps streaming output across the whole window. `EKSEC_MAX_SESSION_MS` is accepted as a legacy fallback. Invalid or non-positive values are ignored and the default is used. |
| `NAIRI_LOG_FILES` | `true` | Set `false` where stdout is collected, such as a Kubernetes pod: nairid then writes no daemon log (`eksecd-*.log`) and no CLI session logs, and removes those left from before. With files on, both are kept for 7 days. |

An agent's own **Session timeout** (Advanced settings in the Nairi dashboard) overrides `NAIRI_MAX_SESSION_MS` for that agent's jobs. nairid applies it per turn, clamped to 10 minutes - 24 hours, and a new value takes effect from the next message in a thread. Agents left on the default, and backends that don't send the setting, use `NAIRI_MAX_SESSION_MS` or 1 hour. When a run hits the timeout, nairid posts "nairid stopped this run after it hit the <timeout> session timeout" to the thread. It commits the run's unfinished work to the job's branch as `WIP: turn stopped`, so a reply after raising the timeout resumes the same session.

#### Running nairid

Once setup is complete, run nairid in your repository directory.

By default, nairid uses Claude Code as the AI assistant with `acceptEdits` permission mode.

### Command Line Options

```bash
nairid [OPTIONS]

Options:
  --agent=[claude|cursor|codex|opencode]  AI assistant to use (default: claude)
  --claude-bypass-permissions             Use bypassPermissions for Claude/Codex (sandbox only)
  --model=MODEL                           Model to use (agent-specific, see examples below)
  -v, --version                           Show version information
  -h, --help                              Show help message
```

### Agent-Specific Usage

#### Claude Code Agent (Default)
```bash
# Standard mode - requires approval for file edits
nairid --agent claude

# Use specific model (options: sonnet, haiku, opus, or full model names like claude-sonnet-4-5-20250929)
nairid --agent claude --model haiku

# Bypass permissions (Recommended in a secure sandbox environment only)
nairid --agent claude --claude-bypass-permissions
```

#### Cursor Agent
```bash
# Use Cursor with specific model (options: gpt-5, sonnet-4, sonnet-4-thinking)
nairid --agent cursor --model sonnet-4
```

#### Codex Agent
```bash
# Standard mode - requires approval for file edits
nairid --agent codex

# Bypass permissions (Recommended in a secure sandbox environment only)
nairid --agent codex --claude-bypass-permissions

# Use specific model (default: gpt-6.1-sol, accepts any model string)
nairid --agent codex --model gpt-6.1-sol
```

#### OpenCode Agent
```bash
# OpenCode requires bypass permissions mode (default model: opencode/claude-sonnet-5-5)
nairid --agent opencode --claude-bypass-permissions

# Use specific provider/model (format: provider/model)
nairid --agent opencode --claude-bypass-permissions --model anthropic/claude-3-5-sonnet
```

**Note**: OpenCode only supports `bypassPermissions` mode. The `--claude-bypass-permissions` flag is required.

### Logging
nairid writes its daemon log to `~/.config/eksecd/instances/<namespace>/logs/` (a new file every 10 MB) and each CLI's session logs to `~/.config/eksecd/logs/` (shared by every instance), with timestamp-based naming. Logs are written to both stdout and files for debugging. Start and continue lines name the job and the message size, and CLI command lines leave the prompt out; when a CLI call fails, the CLI's output for that turn (the agent's messages, the commands it ran and what they returned) still appears in the error line, without Cursor's echo of the prompt. The CLI session logs (`<cli>-session-*.log`) keep each CLI's raw output, which for Cursor includes the prompt. nairid keeps the daemon log and the current CLI's session logs for 7 days. It removes older daemon logs when it starts a new daemon log file, and older session logs at startup and then every hour. With `NAIRI_LOG_FILES=false` it writes no log files and removes the ones left from before, including the session logs of other instances that share the folder.

Every hour nairid also removes what ended jobs left behind: their outbound attachment folders and, for Claude, their saved sessions. A folder that changed in the last 2 hours stays, and so does the attachment folder of a job that another nairid instance of the same config folder holds. If nairid started without its state file (it logs that the file was set aside), this clean-up waits until the set-aside file is removed.

## Development

### Building

```bash
# Build for current platform
make build

# Clean build artifacts
make clean
```

### Testing

```bash
# Run all tests
make test

# Run tests with verbose output
make test-verbose
```

### Linting

```bash
# Run linter
make lint

# Auto-fix linting issues
make lint-fix
```

## Security Recommendations

nairid operates in different permission modes depending on the AI assistant and configuration:

### Secure Mode (Recommended)
- **Claude Code (default)**: Runs in `acceptEdits` mode, requiring explicit approval for all file modifications
- **Codex (default)**: Runs in `acceptEdits` mode with sandbox protections
- **Best Practice**: Use this mode when running nairid on your local development machine

### Bypass Permissions Mode
- **Claude Code with `--claude-bypass-permissions`**: Allows unrestricted system access
- **Codex with `--claude-bypass-permissions`**: Bypasses approvals and sandbox
- **Cursor Agent**: **Always runs in bypass mode by default**
- **OpenCode Agent**: **Only supports bypass mode**

When running in bypass permissions mode, **anyone with access to your Slack workspace or Discord server can execute arbitrary commands on your system with your user privileges**. It's recommended that you use this mode only if you're running the agent in a secure environment like a docker container or a remote, isolated server.

## Contributing

Fork the repository and open a pull request. Contributions are welcome!

## License

MIT License - see [LICENSE](LICENSE) file for details.

## Support

Contact us at support@nairi.ai
