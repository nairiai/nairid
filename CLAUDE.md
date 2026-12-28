# nairid project overview

## What is nairid?

nairid is the Go daemon of the Nairi platform. It runs a coding agent (Claude Code, Codex or OpenCode) on a machine and connects it to Nairi, so that a team can give it work from Slack or Discord. nairid handles the git side: a branch per job, commits, pushes and the state of pull requests.

## Core architecture

### Main components

1. **CLI Agent Interface** (`services/services.go`)
   - Common interface for the coding agents (Claude, Codex, OpenCode)
   - Handles conversation management and session tracking

2. **Socket.IO Client** (`cmd/main.go`)
   - Keeps the connection to the Nairi backend open
   - Passes messages between the backend and the coding agent
   - Dual worker pool architecture for sequential conversations and parallel PR checks

3. **Message Handlers** (`handlers/messages.go`)
   - Processes different message types (start conversation, user messages, idle job checks)
   - Manages conversation lifecycle and git operations

4. **Git Integration** (`usecases/git.go`)
   - Automatic branch creation and management
   - Auto-commit functionality
   - Pull request lookup and status tracking

5. **Application State** (`models/app_state.go`)
   - In-memory tracking of active jobs and conversations
   - Session management for AI assistant interactions

### Supported coding agents

- **Claude Code** (default): Anthropic's CLI tool with configurable permission modes and model selection (use `--model=sonnet|haiku|opus` or full model name)
- **Codex**: OpenAI's coding assistant with model selection
- **OpenCode**: Open-source AI coding agent with multi-provider model support (use `--model=provider/model`). **Only supports `bypassPermissions` mode**.

### Behavior

- **Branch Management**: Creates a `nairid/` branch for each conversation
- **Permission Modes**:
  - `acceptEdits` (secure) - supported by Claude Code and Codex. Claude Code edits files, and other tool calls need approval in its own settings. Codex runs in its `workspace-write` sandbox
  - `bypassPermissions` (sandbox only, unrestricted access) - supported by all agents
  - Note: OpenCode **only supports `bypassPermissions`** and will fail if `acceptEdits` is requested
- **Auto-commit**: Automatically commits changes with descriptive messages
- **PR Management**: Pushes the branch and tracks its pull request. The coding agent opens the pull request, if its rules and permissions allow it
- **Job Lifecycle**: Tracks conversation sessions and cleans up completed jobs
- **Directory locking**: Prevents two instances in the same directory

## Development commands

- **Build**: `make build` - Creates binary in `bin/nairid`
- **Test**: `make test` or `make test-verbose`
- **Lint**: `make lint` or `make lint-fix`
- **Clean**: `make clean` - Removes build artifacts
- **Release**: `make release` - Creates production release with binaries (see Release process below)

## Release process

**IMPORTANT**: When asked to create a new release for nairid, you MUST read and follow the detailed instructions in **[docs/release_nairid.md](docs/release_nairid.md)**.

The release process includes:
1. Cloning repository to temporary directory
2. Analyzing changes since last release
3. Bumping version (patch/minor/major)
4. Updating CHANGELOG.md with categorized changes
5. Committing and pushing version bump
6. Creating formatted release notes (with emojis, following established format)
7. Building binaries for all platforms
8. Creating GitHub release with all binaries and checksums

**Do not attempt to create a release without consulting the documentation first.**

## Environment requirements

- `NAIRI_API_KEY`: Required API key from the Nairi platform (legacy `EKSEC_API_KEY` still read)
- `NAIRI_WS_API_URL`: Optional WebSocket URL (defaults to production; legacy `EKSEC_WS_API_URL` still read)
- Git and GitHub CLI (`gh`) must be configured
- Go 1.26 for building from source

## Security

- Secure mode (acceptEdits) recommended for local development (Claude Code, Codex)
- Bypass permissions mode should only be used in controlled sandbox environments
- Directory locking prevents concurrent instances
- All git operations are tracked and logged
- OpenCode **only supports `bypassPermissions` mode**

## Logs

- Daemon log in `~/.config/nairid/instances/<namespace>/logs/`, agent CLI session logs in `~/.config/nairid/logs/`
- Daemon and session logs are kept for 7 days; `NAIRI_LOG_FILES=false` writes none (stdout only)
- Every hour nairid removes what ended jobs left: outbound attachment folders and, for Claude, the job's sessions
- Both stdout and file logging for debugging
