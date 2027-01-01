## [v0.0.167] - 2027-01-01

### Features

- When Nairi turns on the Slack tools for an organization, its agents can open a file that was shared in one of their Slack channels. Nairi checks the channel and nairid puts the file in that conversation's folder. Without the Slack tools, nothing changes ([#377](https://github.com/nairiai/nairid/pull/377))

### Fixes

- Files that conversations received no longer stay in `/tmp/nairid/attachments` until the machine restarts. nairid removes them 30 days after the conversation's last turn, and files that an agent got itself once the conversation has ended, as it can get them again ([#377](https://github.com/nairiai/nairid/pull/377))

### Upgrade and rollback

- No settings change. To go back, use 0.0.166. Agents are then told that they can't get files during a turn, and files attached to a message for them still reach them

## [v0.0.166] - 2027-01-01

### Features

- When Nairi turns on the Slack tools for an organization, its agents can send files in the middle of a turn, also to another channel or thread. nairid uploads the files that the agent names, and only from that conversation's attachments folder. Without the Slack tools, nothing changes ([#376](https://github.com/nairiai/nairid/pull/376))

### Upgrade and rollback

- No settings change. To go back, use 0.0.165. Agents are then told that they can't send files during a turn, and files still go out when it ends

## [v0.0.165] - 2027-01-01

### Features

- When Nairi turns on the Slack tools for an organization, its agents reply, edit, delete and react in Slack themselves, with Claude Code, Codex and OpenCode. Without them, nothing changes. An agent that ends its turn without an answer is reminded up to three times ([#375](https://github.com/nairiai/nairid/pull/375))

### Upgrade and rollback

- No settings change. To go back, use 0.0.164. Agents then answer in Slack the old way

## [v0.0.164] - 2026-12-31

### Features

- A reply always continues a conversation, however old it is. nairid used to forget a job about a day after its last turn. It still removes the worktree then, to free the disk, but keeps the job and its session. The next message makes a new worktree at the same place, on the old branch if it still exists, and resumes the session. The agent is told that the worktree is new ([#373](https://github.com/nairiai/nairid/pull/373))
- When the saved session itself is gone, the job goes on in a new session, with the earlier messages Nairi sent. A usage limit or a login error never does this ([#373](https://github.com/nairiai/nairid/pull/373))

### Improvements

- `NAIRID_JOB_IDLE_TIME` sets how long a job may be inactive before its worktree is removed, for example `48h`. The default stays 25 hours ([#373](https://github.com/nairiai/nairid/pull/373))

### Upgrade and rollback

- Uncommitted files are still lost when a worktree is removed, as before
- To go back, use 0.0.163. It ignores the jobs this version kept

## [v0.0.163] - 2026-12-31

### Improvements

- Agents get much shorter instructions from nairid. The limits stay the same: look-only jobs change nothing, nothing is pushed to the default branch, and only the person who sent a message can ask for a merge ([#371](https://github.com/nairiai/nairid/pull/371))

### Bugfixes

- An agent whose merge was refused, for example because of failing checks, no longer tries it again when a later message asks for something else ([#372](https://github.com/nairiai/nairid/pull/372))
- Codex and OpenCode, and Claude Code on Windows, no longer take Nairi's own instructions for a person's words and save them to memory. The instructions now stand in a `<system_instructions>` block in front of the message ([#371](https://github.com/nairiai/nairid/pull/371))

### Upgrade and rollback

- No settings or saved files change. A running conversation gets the new per-message rules from its next message on
- To go back, use 0.0.162

## [v0.0.162] - 2026-12-31

### Features

- Agents can keep a memory between conversations. When memory is on for an agent in Nairi, nairid keeps its notes in `~/.nairi/memory` in sync with Nairi and tells Claude Code, Codex and OpenCode where they are. A person can read and edit the notes in the dashboard, and a person's edit always wins. Memory is off until someone turns it on ([#368](https://github.com/nairiai/nairid/pull/368))

### Bugfixes

- A job starts normally when the disk refuses to rename a prepared working folder, as in a hosted sandbox that slept for more than a day. Before, the first few messages after such a sleep ended in "failed to prepare Git environment" ([#369](https://github.com/nairiai/nairid/pull/369))

### Improvements

- The README explains how to run several agents on one machine: give each its own container, VM or sandbox ([#368](https://github.com/nairiai/nairid/pull/368))

### Upgrade and rollback

- Nothing changes while memory is off. With memory on, nairid adds `~/.nairi/memory`, and a Memory section in `~/.claude/rules/nairi-memory.md`, `~/.codex/AGENTS.md` or `~/.config/opencode/AGENTS.md`
- Memory needs the agent's own API key. A key of the whole organization gets no memory
- To go back, turn memory off first, let the agent answer one message so nairid removes the section, and then use 0.0.161

## [v0.0.161] - 2026-12-30

### Improvements

- Agents that Nairi hosts find the tools they install with npm, uv, Go, bun or cargo by name, and those a person installed for them, also in Codex. `npm install -g` works there too ([#365](https://github.com/nairiai/nairid/pull/365))

### Upgrade and rollback

- Nothing changes for self-hosted agents, or in nairid's files and folders. To go back, use 0.0.160

## [v0.0.160] - 2026-12-30

### Features

- When a turn ends, one message lists every pull request the agent opened in it, on any branch and in any repository. Before, only one on the job's own branch was told. Each pull request is told once per conversation ([#364](https://github.com/nairiai/nairid/pull/364))

### Upgrade and rollback

- Nothing changes in nairid's files and folders. To go back, use 0.0.159

## [v0.0.159] - 2026-12-29

### Bugfixes

- nairid no longer leaves a UDP port open after a reconnect. An agent that ran for days could hold thousands of them, enough to disturb the network it runs in ([#362](https://github.com/nairiai/nairid/pull/362))

### Upgrade and rollback

- Restarting nairid frees the ports an older version holds
- Nothing changes in nairid's files and folders. To go back, use 0.0.158

## [v0.0.158] - 2026-12-28

### Features

- A message sent while OpenCode works can now join the running turn, as with Claude Code and Codex. It needs OpenCode 1.19.6 or a later 1.x, and an agent that is set to steer in Nairi. With other OpenCode versions the message waits until the turn is over, as before ([#359](https://github.com/nairiai/nairid/pull/359))

### Upgrade and rollback

- Agents set to queue work as before. For an agent set to steer, nairid runs `opencode serve` for the length of each turn, on loopback and with a random password
- Existing OpenCode conversations go on. Nothing changes in nairid's files and folders. To go back, use 0.0.157

## [v0.0.157] - 2026-12-28

### Features

- A message sent while the agent works can now join the running turn, so the agent reads it before it answers. Without this, the message waits until the turn is over. It needs Claude Code 2.1.308 or Codex 0.166.0, and an agent that is set to steer in Nairi. All other agents, and OpenCode, keep queueing ([#353](https://github.com/nairiai/nairid/pull/353)), ([#354](https://github.com/nairiai/nairid/pull/354))

### Bugfixes

- A Claude conversation can go on after the agent's Claude login or API key changes. From 2.1.341 on, Claude Code can refuse that ([#355](https://github.com/nairiai/nairid/pull/355))

### Improvements

- Prices for the GPT 6.2 and 6.3 Codex models ([#356](https://github.com/nairiai/nairid/pull/356))

### Upgrade and rollback

- Nothing changes until the agent is set to steer
- Nothing changes in nairid's files and folders. To go back, use 0.0.156

## [v0.0.156] - 2026-12-26

### Bugfixes

- OpenCode now runs with its snapshots off. A snapshot held every new file an agent wrote in memory, which could get OpenCode killed on small machines ([#350](https://github.com/nairiai/nairid/pull/350))
- When Claude ends without an answer, the thread now names the reason ([#349](https://github.com/nairiai/nairid/pull/349))

### Upgrade and rollback

- nairid writes `"snapshot": false` to OpenCode's config at start. A `snapshot` value you set yourself stays
- Nothing else changes in nairid's files and folders. To go back, use 0.0.155

## [v0.0.155] - 2026-12-25

### Bugfixes

- nairid no longer crashes when its connection to the backend closes just as it switches to a websocket ([#346](https://github.com/nairiai/nairid/pull/346))
- A message sent right after nairid connects no longer stays unread ([#346](https://github.com/nairiai/nairid/pull/346))
- OpenCode now runs without npm's audit, which could use over 1 GB of memory and get OpenCode killed on small machines ([#345](https://github.com/nairiai/nairid/pull/345))

### Improvements

- When an OpenCode or Codex run is killed from outside, the thread says that it most likely ran out of memory ([#345](https://github.com/nairiai/nairid/pull/345))
- Built with Go 1.26.12, and with newer versions of socket.io and the other dependencies. `govulncheck` found 27 vulnerabilities in the code nairid uses before, and none now ([#346](https://github.com/nairiai/nairid/pull/346))

### Upgrade and rollback

- `npm install` run by an OpenCode agent no longer prints an audit summary. To keep the audit, set `npm_config_audit=true` in nairid's environment
- Nothing changes in nairid's files and folders. To go back, use 0.0.154

## [v0.0.154] - 2026-12-24

Second of two releases for the rename of nairid's folders from eksecd to nairid. This one uses the new names. Nothing has to be changed by hand.

### Improvements

- At start nairid moves `~/.config/eksecd` to `~/.config/nairid` and leaves a link at the old name, so scripts, prompts and older versions that use the old path keep working. The same goes for `/tmp/eksecd/attachments`, now `/tmp/nairid/attachments`
- New job worktrees go in `~/.nairi_worktrees` and new job folders in `~/.nairi_jobs`. Existing ones stay where they are until their jobs end, and the clean-ups cover both
- Daemon logs are named `nairid-*.log`. The old `eksecd-*.log` files are still removed after 7 days

### Upgrade and rollback

- nairid keeps using the old config folder, and logs why, while another nairid runs on the machine, when the folder is a mounted volume, and where the system can't swap two names in one step, such as on Windows. It tries again at each start. A folder set with `NAIRI_CONFIG_DIR` or `EKSEC_CONFIG_DIR` is never moved
- New worktrees and job folders stay under the old names where those are a mounted volume or a link
- A leftover `~/.config/nairid` from 0.0.90 beside `~/.config/eksecd` is renamed to `~/.config/nairid.set-aside-<number>`. Nothing in it is used, and nairid never deletes it
- Commands that don't follow links, such as `find ~/.config/eksecd` or `find /tmp/eksecd/attachments`, find nothing at the old paths. End the path with a slash, or use the new one
- To go back, use 0.0.153 or 0.0.152: they find the config, worktrees and job folders under the new names, and continue their jobs. Older versions don't continue or clean up work in `~/.nairi_worktrees` and `~/.nairi_jobs`

## [v0.0.153] - 2026-12-24

Includes everything in v0.0.152, which was only published as a pre-release. Read its rollback note below too.

### Improvements

- After an outage of the backend, waiting replies are sent again within 10 seconds of the reconnect ([#340](https://github.com/nairiai/nairid/pull/340))

### Bugfixes

- Files an agent sends are no longer lost when their upload fails: they are kept, up to 200 MB in total, and uploaded before their reply. If a file can't be uploaded, the reply names it ([#340](https://github.com/nairiai/nairid/pull/340))
- Only nairid's own user can read its state files, which hold the messages of every job. Files that older versions left are restricted at start ([#339](https://github.com/nairiai/nairid/pull/339))

### Upgrade and rollback

- An older version sends a waiting reply without its files, and makes the state file readable for other users again

## [v0.0.152] - 2026-12-24

First of two releases for the rename of nairid's folders from eksecd to nairid. This one reads the new names, and moves nothing. A new install still gets its folders under the old names. It is the version to go back to from the next one.

### Improvements

- nairid also finds its config in `~/.config/nairid` when there is no `~/.config/eksecd`, or when that is a link to it. A real `~/.config/eksecd` is always the one used ([#336](https://github.com/nairiai/nairid/pull/336))
- The clean-ups also cover job worktrees in `~/.nairi_worktrees` and job folders in `~/.nairi_jobs`, where a later release will make them ([#337](https://github.com/nairiai/nairid/pull/337))

### Bugfixes

- The clean-up at start no longer deletes a job's worktree whose link to its repository is relative, as git writes it with `worktree.useRelativePaths` ([#337](https://github.com/nairiai/nairid/pull/337))
- The clean-up of worktrees no job has no longer deletes a job's worktree that the state file names by another path to the same folder ([#337](https://github.com/nairiai/nairid/pull/337))

### Upgrade and rollback

- The state file is unchanged: 0.0.151 and this version load each other's state files
- A machine that has only `~/.config/nairid`, which 0.0.90 made, now keeps its state there. 0.0.151 does not look in it, so before going back to 0.0.151 on such a machine, stop nairid and rename the folder to `~/.config/eksecd`. Otherwise 0.0.151 starts without its jobs and deletes their worktrees. Rename nothing if `NAIRI_CONFIG_DIR` or `EKSEC_CONFIG_DIR` is set: both versions use the folder it names

## [v0.0.151] - 2026-12-22

### Bugfixes

- Socket.IO polling, which connects first, now goes through the environment's `HTTPS_PROXY` for the backend's host, as the API calls and WebSocket already did. nairid now connects on a Daytona sandbox whose only way out is the proxy. With no proxy set nothing changes, and an invalid proxy address fails the connection rather than going direct ([#329](https://github.com/nairiai/nairid/pull/329))

### Removed

- The Cursor harness: `--agent cursor` is rejected at start ([#334](https://github.com/nairiai/nairid/pull/334))
- The boot-time copy of a `state.json` from before v0.0.105 into the namespaced path ([#334](https://github.com/nairiai/nairid/pull/334))
- Dead code from the eksecd rename; the agent CLIs share one error wrapper ([#333](https://github.com/nairiai/nairid/pull/333))

## [v0.0.150] - 2026-12-22

### Bugfixes

- Extra repo clones now land on a Daytona sandbox. The clone gets the proxy and certificate variables of nairid's env over stdin, so git reaches GitHub through the sandbox's proxy that fills in the login, and no proxy password is in a command line. A failed clone waits 1 min, then 5 min, before its next try, and a pass asked for while another runs is no longer dropped ([#330](https://github.com/nairiai/nairid/pull/330))
- Codex's stdio MCP servers get the proxy and certificate variables, so a server like mcp-remote works on a Daytona sandbox. Where the image asks for the system CA store only through `UV_NATIVE_TLS`, which uv 0.14 ignores, they also get `UV_SYSTEM_CERTS=true`, so a cold `uvx` install trusts the proxy ([#331](https://github.com/nairiai/nairid/pull/331))

## [v0.0.149] - 2026-12-20

### Features

- A managed agent with no `AGENT_HTTP_PROXY`, as in a Shard sandbox, now probes the Nairi MCP gateway directly with its `CCASECRET_` placeholder, which the sandbox's egress proxy swaps for the real key. If the probe fails it keeps only stdio servers and re-probes, as before ([#327](https://github.com/nairiai/nairid/pull/327)). The key reaches the sandbox with claudecontrol#1290

### Bugfixes

- nairid retries artifact downloads at start and on refresh (no answer, 429 and 5xx; 5 attempts over 30 to 60 s) and keeps the last full download when the backend keeps failing, instead of exiting at start ([#324](https://github.com/nairiai/nairid/pull/324))

## [v0.0.148] - 2026-12-17

### Features

- nairid reconnects as soon as its machine wakes from a pause: it drops the dead socket, reconnects without backoff, reloads `.env` and refreshes stale pool worktrees ([#317](https://github.com/nairiai/nairid/pull/317)). It logs `⏰ Woke from a pause`
- nairid tells the backend whether it is idle, with a new `idle_report_v1` event on each idle/busy change, on every connect and after each ping ([#318](https://github.com/nairiai/nairid/pull/318))
- nairid checks for queued jobs as soon as it connects, so a job sent while the machine was paused gets its reply in about a second, not up to 30 s later ([#319](https://github.com/nairiai/nairid/pull/319))
- nairid starts faster: it keeps the skills, rules and MCP configs from the last start when the backend says they did not change, runs the start-up steps side by side, and logs one `🚀 nairid ready in …` line ([#321](https://github.com/nairiai/nairid/pull/321)). Needs the backend from claudecontrol#1273
- On a managed agent nairid writes skills and rules to the agent's home in one call per folder, not one per file ([#322](https://github.com/nairiai/nairid/pull/322))

### Bugfixes

- nairid stops within 30 s on shutdown: no new turn starts, running turns get 25 s (`NAIRI_SHUTDOWN_DRAIN_MS`), then the agent CLIs are stopped and the outbox is flushed. A turn stopped this way runs again after the restart ([#320](https://github.com/nairiai/nairid/pull/320)). Docker's default 10 s stop timeout cuts the drain short, so containers need a 30 s stop timeout

### Compatibility

- The state file is unchanged: 0.0.147 and this version load each other's state files

## [v0.0.147] - 2026-12-11

### Bugfixes

- The hourly clean-up of ended jobs now also removes the Claude sessions of an agent whose `~/.claude/projects` folder is open to the agent user only (mode 700). nairid lists that folder as the agent user when it may not open it itself, and logs no more "failed to list" warning ([#314](https://github.com/nairiai/nairid/pull/314)). A folder nairid can open is listed as before

### Compatibility

- The state file is unchanged: 0.0.146 and this version load each other's state files

## [v0.0.146] - 2026-12-11

### Features

- `NAIRI_LOG_FILES=false` turns nairid's log files off where stdout is already collected, such as a Kubernetes pod: no daemon log (`eksecd-*.log`), no CLI session logs, and the ones left from before are removed at start ([#304](https://github.com/nairiai/nairid/pull/304)). The default keeps the files
- Every hour nairid removes what ended jobs left on the disk ([#304](https://github.com/nairiai/nairid/pull/304))
  - The outbound attachment folders of ended jobs, and the files of a turn whose upload failed
  - For Claude, the saved sessions of ended jobs, from worktrees and job folders. The agent's memory and the repository's own projects stay
  - A folder that changed in the last 2 hours stays, and so does the attachment folder of a job another nairid instance of the same config folder holds
  - The clean-up waits while a set-aside state file holds clean-ups back
  - Codex, Cursor and OpenCode keep their sessions for now

### Bugfixes

- Daemon logs now expire after 7 days, like session logs. Before, nairid never removed them ([#304](https://github.com/nairiai/nairid/pull/304))

### Compatibility

- The state file is unchanged: 0.0.145 and this version load each other's state files
- On the first start, daemon and session logs older than 7 days are removed, and the attachment folders and Claude sessions of jobs that ended and were idle for more than 2 hours

## [v0.0.145] - 2026-12-09

### Bugfixes

Follow-ups for jobs with several repositories ([#305](https://github.com/nairiai/nairid/pull/305)). An agent with one repository runs the same code as in 0.0.144.

- After a pull request of a job with several repositories was merged or closed, the next message moves that repository to a fresh branch from the newest default branch, as a job with one repository already does. The agent is told: "PR #41 was merged. You are on a fresh branch in acme/web. The old branch was nairid/x."
  - A repository moves only when its folder is on its branch, nothing is uncommitted and every commit is on GitHub. Otherwise it stays on its branch
- One pass of the job folder clean-up stops asking GitHub after 2 minutes and keeps the folders it could not decide on
- A failed take of a former home repository's clone is logged with its reason, and the settings written so far are taken out again
- A job with several repositories gets the "Work saved on branch …" line once per repository when the agent pushed the branch itself and no pull request is open. The secure-mode sentence now comes only after nairid's own save, as for one repository

### Compatibility

- A state file from 0.0.144 loads, and 0.0.144 loads a state file from this version
- After going back to 0.0.144 and forward again, the "Work saved" line of a repository can repeat once

## [v0.0.144] - 2026-12-07

### Features

- The agent now opens its own pull requests ([#292](https://github.com/nairiai/nairid/pull/292), [#294](https://github.com/nairiai/nairid/pull/294))
  - In a job that may change code, the agent gets Nairi's rules on every turn: commit, `git push -u origin HEAD`, open a ready pull request with `gh pr create`, keep one open pull request per job, never push to the default branch. The agent's own rules and the person's words win
  - nairid no longer opens pull requests or rewrites their title and text
  - After a turn nairid saves work the agent did not push to the job's branch and tells the thread: "Work saved on branch …"
  - Self-hosted: `gh` must be installed and logged in for the agent's user
  - Secure mode: the agent cannot push or open a pull request by itself; its work is saved to a branch, with no pull request
- A merged or closed pull request no longer ends a job ([#296](https://github.com/nairiai/nairid/pull/296))
  - The next message continues on a fresh branch from the newest default branch
  - No "Job complete" message and no `conversation.completed` webhook at merge time; a job ends after 24 hours or when a person reacts with ✅
- A pre-push hook file appears in the repository's `.git/hooks` and refuses the agent's push to the default branch ([#283](https://github.com/nairiai/nairid/pull/283))
  - It is not installed where husky (`core.hooksPath`), Git LFS or the repository's own `pre-push` hook exists, so a branch protection rule on the default branch is recommended
- An agent can work in up to five repositories: `--repo` can be given more than once, and a job with several repositories works in a job folder with one checkout per repository ([#286](https://github.com/nairiai/nairid/pull/286), [#287](https://github.com/nairiai/nairid/pull/287), [#289](https://github.com/nairiai/nairid/pull/289), [#290](https://github.com/nairiai/nairid/pull/290), [#291](https://github.com/nairiai/nairid/pull/291), [#295](https://github.com/nairiai/nairid/pull/295), [#298](https://github.com/nairiai/nairid/pull/298), [#299](https://github.com/nairiai/nairid/pull/299)). An agent with one repository works as before
- A look-only job gets its rule on every turn, and the thread is told when the agent made a commit, pushed or opened a pull request anyway ([#284](https://github.com/nairiai/nairid/pull/284), [#297](https://github.com/nairiai/nairid/pull/297))
- A job keeps the first thread link it got, and only a plain https link is used. Thanks to @navidemad for the thread-link lines ([#301](https://github.com/nairiai/nairid/pull/301))
- Claude Code adds no co-author lines to the agent's commits and PRs, from Claude Code 1.0.69 ([#278](https://github.com/nairiai/nairid/pull/278))

### Bugfixes

- nairid's own pushes name the branch and never go to the default branch ([#288](https://github.com/nairiai/nairid/pull/288))
- Job branches no longer follow the default branch, so a plain `git push` never suggests it ([#279](https://github.com/nairiai/nairid/pull/279))
- The agent's own `git commit` works on hosted agents with a repository ([#277](https://github.com/nairiai/nairid/pull/277))
- Codex and Cursor start in the job's folder ([#282](https://github.com/nairiai/nairid/pull/282))
- Outbound files: the job's folder is handled without following links, a secure-mode agent can write it, and a file over 50 MB is not sent ([#280](https://github.com/nairiai/nairid/pull/280), [#281](https://github.com/nairiai/nairid/pull/281), [#285](https://github.com/nairiai/nairid/pull/285))
- Edits left by a cut-short turn are saved to the job's branch before the next pull, instead of the autostash of 0.0.143

### Compatibility

- A state file from 0.0.143 loads, and 0.0.143 loads a state file from this version
- A gh older than 2.18 still notices a merged pull request

## [v0.0.143] - 2026-12-03

### Bugfixes

- A job whose turn was cut short (pod kill, OOM) can be continued ([#274](https://github.com/nairiai/nairid/pull/274))
  - The pull before a follow-up keeps the uncommitted edits of the cut-short turn, instead of failing every time with "cannot pull with rebase: You have unstaged changes"
  - If those edits conflict with new commits on the branch, they are set aside in git stash and the turn fails with a message asking to send it again; the next message starts from the latest branch

## [v0.0.142] - 2026-11-27

### Features

- Prompts stay out of the daemon log ([#253](https://github.com/nairiai/nairid/pull/253))
  - Start and continue log lines carry the job id and message size, and the CLI command lines leave the prompt out
  - A failed CLI call still logs the CLI's output for that turn (the agent's messages, the commands it ran and what they returned), without Cursor's echo of the prompt
  - CLI session logs keep each CLI's raw output, which for Cursor includes the prompt
- A finished or failed job no longer keeps its last message on disk ([#253](https://github.com/nairiai/nairid/pull/253)). A job that failed or was stopped before its CLI session existed keeps its first message until the next reply starts it over or the idle check removes it

### Bugfixes

- The daemon log rotates at 10 MB as intended; it rotated at 1 KB, which left thousands of small files ([#253](https://github.com/nairiai/nairid/pull/253))

## [v0.0.141] - 2026-11-13

### Bugfixes

- Forget a job the backend switched to another agent ([#268](https://github.com/nairiai/nairid/pull/268))
  - A turn stopped because of a switch pushes no work-in-progress commit and opens no PR
  - A late copy of a message from a poll can no longer restart the forgotten job
  - Single-repo mode resets tracked edits before checking out the default branch
- A start for a job that already has a session continues it ([#273](https://github.com/nairiai/nairid/pull/273))
  - If the job's worktree or branch is gone, it starts fresh instead

## [v0.0.140] - 2026-11-10

### Bugfixes

- The daemon's own git and gh calls on managed agents go through the secret proxy ([#267](https://github.com/nairiai/nairid/pull/267))

## [v0.0.139] - 2026-11-08

### Bugfixes

- Keep the websocket upgrade from stalling on a finishing poll ([#266](https://github.com/nairiai/nairid/pull/266))
- Cap how far one skill file may expand when extracting ([#264](https://github.com/nairiai/nairid/pull/264))

## [v0.0.138] - 2026-11-07

### Bugfixes

- Git and gh in the repo and job worktrees run as the agent user ([#263](https://github.com/nairiai/nairid/pull/263))
  - Repo hooks and git config that the agent can edit no longer run with the daemon's privileges

## [v0.0.137] - 2026-11-06

### Bugfixes

- Keep a conversation's first message across a restart ([#262](https://github.com/nairiai/nairid/pull/262))

## [v0.0.136] - 2026-11-06

### Bugfixes

- Handle an unreadable state file ([#260](https://github.com/nairiai/nairid/pull/260))

## [v0.0.135] - 2026-11-05

### Bugfixes

- Env values with special characters reach the agent CLI unchanged ([#258](https://github.com/nairiai/nairid/pull/258))
  - In managed mode, a value with a space, `&`, `;`, `$` or a quote could stop the CLI from starting or reach it altered
  - Env entries are now quoted the same way as args, so every value passes through byte for byte
- Attachments in a thread no longer overwrite each other ([#259](https://github.com/nairiai/nairid/pull/259))
  - Files were named by their position in the message, so two same-type attachments on different messages shared one path
  - Each file is now named by its attachment ID; IDs that can't be a file name are refused before the fetch

## [v0.0.134] - 2026-11-05

### Bugfixes

- The idle check no longer completes a job while a turn is running or a follow-up is waiting ([#254](https://github.com/nairiai/nairid/pull/254))
  - A PR merged or closed during a turn used to complete the job mid-turn, so the backend dropped the reply and queued follow-ups were wiped
  - The check now skips a job with an accepted message or a running turn and retries on the next sweep; a stuck job with nothing running still completes
  - A failed turn no longer evicts its own job, so a buffered follow-up can't start a second processor on the same session and worktree

## [v0.0.133] - 2026-11-03

### Bugfixes

- A reply the backend keeps refusing no longer stalls the agent's new turns ([#252](https://github.com/nairiai/nairid/pull/252))
  - Saved replies are retried on their own, with backoff from 1 minute up to 10 minutes, so new replies never wait on them
  - A job's replies still reach the backend in order, so a job is never marked done before its last reply arrives

## [v0.0.132] - 2026-11-03

### Bugfixes

- Messages and replies survive a restart: delayed, never dropped ([#251](https://github.com/nairiai/nairid/pull/251))
  - A message is marked handled only when its turn ends, so one cut by a restart or redeploy is picked up again instead of skipped
  - Follow-ups queued behind a turn stay queued when that turn ends, and recovery replays them with their full payload
  - Replies are saved to disk before they are sent and resent after a restart or a backend outage until the backend accepts them
  - A failed turn is acked once instead of being redelivered for an hour

## [v0.0.131] - 2026-11-03

### Bugfixes

- A turn that errors no longer holds the agent's worker slot ([#250](https://github.com/nairiai/nairid/pull/250))
  - If a turn failed after its job was marked in progress (for example an attachment fetch or an auto-commit step), the job's processor stayed open until the next message or the idle sweep, so other threads waited behind it
  - The job is now marked failed when its turn errors, unless a newer turn of the same job has taken over

## [v0.0.130] - 2026-11-03

### Bugfixes

- Job recovery after a restart works again ([#249](https://github.com/nairiai/nairid/pull/249))
  - Since dedup state is saved to disk, recovery dropped in-flight jobs and queued messages as already seen, so they never got a reply
  - Recovery now skips only the seen check; the id stays marked seen, so a redelivery of the same message is still deduped

### Chores

- Removed the last `AGENT_MCP_PROXY` references ([#248](https://github.com/nairiai/nairid/pull/248))

## [v0.0.129] - 2026-11-02

### Features

- Self-hosted agents refresh their config without a restart ([#246](https://github.com/nairiai/nairid/pull/246))
  - New `refresh_config_v1` message re-applies env vars and re-downloads rules, MCP config, skills and OpenCode permissions
  - Removed items go too: env vars get their local value back; the last rule or MCP server is cleared only where nairid deployed it
  - An agent off the MCP gateway tries it again first; running turns keep their CLI, new turns read the new config
- nairid sends `X-Nairid-Version` in the Socket.IO handshake ([#247](https://github.com/nairiai/nairid/pull/247)), so the backend only sends refreshes to versions that handle them

### Bugfixes

- nairid stops gracefully on SIGTERM, not only on SIGINT ([#243](https://github.com/nairiai/nairid/pull/243)), so `docker stop` and systemd no longer hard-kill it
- Codex runs pass `-c features.apps=false -c features.plugins=false` ([#244](https://github.com/nairiai/nairid/pull/244)), so they no longer load the user's ChatGPT apps and plugins
- Self-hosted Claude in `acceptEdits` mode gets an `--allowedTools` rule per configured MCP server ([#245](https://github.com/nairiai/nairid/pull/245)), so gateway and attached MCP calls are no longer denied

## [v0.0.128] - 2026-11-02

### Features

- Agents reach remote MCP servers through the Nairi agent MCP gateway ([#242](https://github.com/nairiai/nairid/pull/242))
  - Each agent config gets one `nairi` HTTP entry pointing at the backend's `/api/agents/mcp` gateway, which fans out to the agent's remote and Composio MCP servers; stdio servers still run in the sandbox
  - Managed agents authenticate with the `CCASECRET_NAIRI_MCP_KEY` placeholder through the secret proxy; if the gateway is unreachable they run stdio-only and re-probe every 5 minutes
  - Self-hosted agents fetch a real MCP key from `/api/agents/mcp-key`; on any gateway failure, and for private-network servers, remote servers stay local
  - Requests carry `X-Nairid-Version`, so the backend serves gateway-shaped configs; managed agents drop remote servers and Composio wrappers at download
  - Codex gateway runs set `mcp_optional_startup_grace_ms = 10000`; a customer server named `nairi` becomes `nairi-2`
  - mcproxy support is removed from nairid

## [v0.0.127] - 2026-11-01

### Bugfixes

- Codex shell commands now go through the secret proxy ([#241](https://github.com/nairiai/nairid/pull/241))
  - Codex `shell_environment_policy` is `inherit = "all"` with `ignore_default_excludes`, so shell commands keep `HTTP(S)_PROXY`, `NO_PROXY`, the CA variables and vault placeholders, as Claude Code shells do
  - A shell `curl` now gets placeholder secrets filled and the proxy's path blocks applied, instead of going out direct
  - On Windows, blocked daemon env names are matched case-insensitively so mixed-case credentials stay out of agent processes

## [v0.0.126] - 2026-11-01

### Performance

- Move the worktree staleness fetch off the job's hot path ([#240](https://github.com/nairiai/nairid/pull/240))
  - `Acquire()` no longer runs a synchronous `git fetch` + staleness check per job, saving ~1.1-1.4s on every turn
  - The background replenisher now refreshes stale pool worktrees every 20s (was 5 minutes), so handed-out worktrees stay close to origin

### Bugfixes

- Disable claude.ai connectors on every claude invocation ([#239](https://github.com/nairiai/nairid/pull/239))
  - Every `claude` process gets `ENABLE_CLAUDEAI_MCP_SERVERS=false`, so agents no longer inherit the account's personal claude.ai connectors (Gmail, Drive, Calendar, Slack)
  - Trims ~0.5-0.7s of startup per invocation; codex, cursor-agent and opencode are unaffected

## [v0.0.125] - 2026-10-31

### Features

- Per-agent session timeout ([#231](https://github.com/nairiai/nairid/pull/231))
  - Optional `session_timeout_ms` on `start_conversation`, `user_message` and each job in `GET /jobs`; per turn it wins over `NAIRI_MAX_SESSION_MS` (default 1h), clamped to 10m-24h
  - A timed-out run reports a plain timeout error instead of the agent's last progress text, keeps its session and commits its work as `WIP: turn stopped`, so a reply resumes it
  - A failed turn's error is posted once instead of twice
  - Backward compatible: no field keeps today's behaviour

### Performance

- Connect to the backend without waiting for the whole worktree pool ([#229](https://github.com/nairiai/nairid/pull/229))
  - Startup hold for a pool of 3 drops from ~6-7s to ~1s: startup is released after the first worktree is ready, and reset/fetch run once per fill cycle
  - Pool branch mutations are serialized and the GitHub token is applied before pool initialization

### Bugfixes

- Name the agent CLI that failed instead of Claude ([#230](https://github.com/nairiai/nairid/pull/230))
  - A failing Codex turn now reads `error starting codex session: ... Codex command failed` instead of blaming Claude

## [v0.0.124] - 2026-10-31

### Features

- Support the codex ultra effort and the GPT-6 model line ([#228](https://github.com/nairiai/nairid/pull/228))
  - `ultra` is accepted as a reasoning effort level; Codex lists it for the GPT-6 Sol/Astra/Terra and GPT-5.6 Sol/Terra models, and the backend only sends it for models that have it
  - GPT-6 and GPT-5.6 tiers are priced explicitly; GPT-6 turns used to leave cost NULL and `gpt-5.6-sol` was billed at the gpt-5 rate
  - Default models when `--model` is omitted: codex `gpt-6.1-sol`, opencode `opencode/claude-sonnet-5-5`

## [v0.0.123] - 2026-10-26

### Features

- Stop a running turn on request ([#227](https://github.com/nairiai/nairid/pull/227))
  - New `stop_turn_v1` message (also carried by the job poll as `stop_requested` / `stop_requested_by` / `stop_requested_at`) cancels the job's running turn: the CLI's process group gets SIGINT, then SIGTERM after 10 s and SIGKILL after 20 s more, so the CLI can save its session
  - nairid answers `turn_stopped_v1` with `outcome` (`stopped` or `not_running`), the processed message id and the session id the CLI printed, so the next reply resumes the same conversation
  - A stopped may-change-code turn gets a plain `WIP: turn stopped` commit on the job's branch, pushed with its upstream set, instead of the usual auto-commit, PR and answer; a look-only turn commits nothing
  - Follow-ups queued behind a stopped turn are dropped; a first turn stopped before any session id keeps the job in its mode, effort and system prompt so the next reply starts it over
  - The same request seen on the socket and the job poll is handled once; a stop is never reported as "nairid encountered error"
  - Backends that never send a stop are unaffected

## [v0.0.122] - 2026-10-02

### Bugfixes

- Keep ask mode when a conversation is restarted or recovered ([#226](https://github.com/nairiai/nairid/pull/226))
  - A reply that restarts a conversation with no CLI session now carries the job's mode; an empty mode used to run as execute (no ask-mode instructions, execute-only post-turn steps)
  - The job state saved before a follow-up runs now keeps `Mode`, so a follow-up recovered after a crash stays in ask mode
  - Crash recovery of an unstarted conversation passes the mode too

## [v0.0.121] - 2026-10-02

### Bugfixes

- Keep the reasoning effort on every turn of a conversation ([#225](https://github.com/nairiai/nairid/pull/225))
  - `AppState.GetJobData` / `GetAllJobs` copied `JobData` field by field and dropped `ReasoningEffort`, so every follow-up turn ran at the model default on all three CLIs; both now copy the whole struct
  - A reply that is upgraded to a conversation start (no CLI session yet) and crash recovery of an unstarted conversation now carry the job's level
  - `JobData` also stores `effort_model`, the model the level was checked against; every turn re-resolves the level against the model the agent runs now, so a model switch drops it (Codex fails on unsupported levels) and switching back restores it
  - Follow-up turns now log `Reasoning effort for job <id>: <level|model default>` too

## [v0.0.120] - 2026-10-02

### Features

- Send the description Claude writes with each Bash command ([#224](https://github.com/nairiai/nairid/pull/224))
  - Progress events carry a new optional `tool_description` field on both the tool start and its paired result, holding the short "what this command does" line Claude Code attaches to every `Bash` call
  - `tool_input` still holds the raw command, so existing readers are unchanged; only `Bash` sends a description
  - The backend uses it to show what each step is for in the Slack checklist instead of the bare program name; backends that don't know the field ignore it

## [v0.0.119] - 2026-10-01

### Features

- Pass a per-conversation reasoning effort to the agent CLI ([#223](https://github.com/nairiai/nairid/pull/223))
  - `start_conversation` payloads may carry `reasoning_effort` and `reasoning_effort_model`; nairid maps the level to each CLI's flag (`claude --effort`, `codex -c model_reasoning_effort=`, `opencode --variant`) and passes it on every run, new and resumed
  - The level is fixed at conversation start and persisted in `JobData`, so replies (including after a restart) reuse it
  - Unknown levels are dropped with a warning, and the level is applied only when `reasoning_effort_model` matches the agent's own `--model`; with no field in the payload the CLI command is unchanged
  - Each new job logs `Reasoning effort for job <id>: <level|model default>`

### Bugfixes

- Stop the idle check from reverting completed job status and leaking worker slots ([#222](https://github.com/nairiai/nairid/pull/222))
  - `checkJobIdleness` wrote a whole `JobData` snapshot back to cache the PR ID, which could revert a just-persisted `completed` status to `in_progress` and leave the job processor holding a worker slot until the 25h idle eviction
  - New `AppState.SetJobPullRequestID` updates only that field under the lock and does not recreate a job removed in the meantime
- Bypass the proxy for loopback and run OpenCode v2 in standalone mode ([#221](https://github.com/nairiai/nairid/pull/221))
  - `InjectProxyEnv` now always adds `localhost,127.0.0.1,::1` to `NO_PROXY`, so OpenCode v2's local background server is reachable
  - On OpenCode v2+ nairid passes `run --standalone` so each run gets its own server with the caller's proxy env; OpenCode v1 commands are unchanged

## [v0.0.118] - 2026-09-22

### Security

- Redact GitHub token from logs and user-facing error messages ([#220](https://github.com/nairiai/nairid/pull/220))
  - Once the remote is rewritten to `https://x-access-token:<token>@github.com/...`, every log line that printed the remote URL leaked the token in plaintext. `RedactURLCredentials` now strips the userinfo at every remote-URL log site in the git client (`getRawRemoteURL`, `GetRemoteURL`, `GetRepositoryIdentifier`, `ValidateRemoteAccess`, `UpdateRemoteURLWithToken`, `GetRemoteURLInWorktree`) and in the messages built by `parseRemoteAccessError`
  - Added a logger-level scrub that removes `x-access-token:...@` from every emitted line as a safety net for git's own error output at call sites the code does not control
  - Outbound error messages are redacted before being posted to Slack/Discord, and rotating log files are now created `0600` instead of world-readable `0644`
  - Unit tests cover both redaction helpers (PAT/installation tokens, embedded-in-output, plain HTTPS, and SSH remotes left untouched)

## [v0.0.117] - 2026-09-14

### Features

- Attribute merged-PR job completion to whoever merged it ([#219](https://github.com/nairiai/nairid/pull/219))
  - When a job completes because its pull request was merged, the completion message now reads `Job complete - Pull request was merged by <name>` instead of the bare `Job complete - Pull request was merged`, so users no longer have to ask the agent who merged the PR
  - The merger is resolved via `gh pr view --json mergedBy` (by stored PR ID when available, otherwise by branch), preferring the GitHub display name and falling back to the login
  - Best-effort by design: the lookup only runs on the terminal `merged` path, and any failure logs a warning and falls back to the plain "was merged" message, so it never blocks job completion. No new GitHub token scope is required — it reuses the same `gh pr view` call already used for PR state

## [v0.0.116] - 2026-09-06

### Bugfixes

- Treat empty OpenCode agent turns as an empty result instead of a hard error ([#218](https://github.com/nairiai/nairid/pull/218))
  - When an OpenCode session finished a turn without emitting a text message, result extraction returned `no text message found`, which nairid surfaced as `failed to extract OpenCode result` and failed the whole session start. Legitimate empty turns (e.g. a turn that only ran tools, or produced no final assistant text) were treated as fatal
  - `extractResult` now treats a turn with no text message as a valid empty result rather than erroring, so the session completes normally instead of aborting
  - Updated unit tests to cover the empty-turn path

## [v0.0.115] - 2026-07-01

### Security

- Clear Trivy HIGH/CRITICAL findings in Go dependencies and toolchain ([#215](https://github.com/nairiai/nairid/pull/215))
  - Bumps `golang.org/x/crypto` `v0.47.0` → `v0.52.0` (9 HIGH, `x/crypto/ssh` family) and `golang.org/x/net` `v0.49.0` → `v0.55.0` (6 HIGH, HTML render / HTTP2 / idna); `x/sys` and `x/text` move transitively. All four are indirect dependencies
  - Bumps the `go` directive `1.24.1` → `1.25.11`, clearing the flagged stdlib CVEs including CRITICAL `CVE-2025-68121` (crypto/tls incorrect certificate validation during TLS session resumption). `1.25.11` is the highest `1.25.x` fix version in the report, so it clears every flagged stdlib CVE
  - Required CI adjustments downstream of the `go` bump: golangci-lint `v1.64.8` → `v2.12.2` (action `v6` → `v8`, first release built with go1.25), CI now reads the Go version from `go.mod` (`go-version-file`) instead of a stale `1.21` pin, and one staticcheck `QF1006` nit is fixed with a behavior-identical loop rewrite
  - Scope: source-level findings only (Go modules + stdlib). Runtime-image OS packages and bundled CLI tooling are handled where that image is built

## [v0.0.114] - 2026-06-15

### Bugfixes

- Extract Claude session id from result event, not first hook event ([#213](https://github.com/nairiai/nairid/pull/213))
  - On `claude --resume <id> -p --output-format stream-json --verbose`, Claude Code emits `SessionStart` hook events FIRST, carrying the CLI's bootstrap session id, BEFORE `switchSession()` swaps in the actual resumed id. `extractSessionID` returned the first non-empty `session_id` in the stream and so persisted that ephemeral hook id. The next `--resume` then failed with `No conversation found with session ID: <ephemeral>` because that id was never written to disk — only the resumed/on-disk id appears in the system init event onward and in the result event
  - When the failed resume returned `exit status 1`, the backend's `ProcessSystemMessage` matched `isAgentErrorMessage` → archived the job → the next user reply created a brand-new conversation seeded only from the visible thread. In-session state (TODO list, scratchpad, anything not echoed to the channel) was silently lost
  - Only fires when a SessionStart hook is configured (project-level `.claude/settings.json`, repo-level checked-in config, or user-level `~/.claude/settings.json` on self-hosted hosts) — which is why the bug was intermittent and only surfaced in real-world setups where Claude Code was also used interactively. Managed agent containers don't configure hooks, so they were silently relying on the first-vs-result session id being equal
  - Fix: `extractSessionID` now walks messages back-to-front and prefers the `result` event's `session_id` (always the post-switch / on-disk id). Falls back to the last non-empty `session_id` if the CLI exits before emitting a result event (defensive — covers mid-stream session switches, malformed result events, and CLI crashes). Pure transform — no concurrency state, works identically for `MAX_CONCURRENCY=1` and worktree mode
  - Added 5 new unit tests including a verbatim replay of the line ordering captured from real `claude 2.1.139 --resume` output with a SessionStart hook configured

## [v0.0.113] - 2026-06-10

### Features

- Make CLI session timeout configurable via `NAIRI_MAX_SESSION_MS` ([#212](https://github.com/nairiai/nairid/pull/212))
  - The per-CLI-session timeout was previously hardcoded at 1 hour in `clients/process.go`. Any single agent turn (plan → implement → test in one run) was force-killed at the 60-minute mark, regardless of how the daemon was deployed — long single-turn workloads required a nairid rebuild to lift the cap
  - Replaces the hardcoded `DefaultSessionTimeout` constant with a `SessionTimeout()` accessor that reads `NAIRI_MAX_SESSION_MS` (with `EKSEC_MAX_SESSION_MS` accepted as a legacy fallback) as an integer number of milliseconds. Invalid or non-positive values fall back to the 1-hour default and emit a warning log so misconfiguration is visible
  - All four CLI client packages (`claude`, `codex`, `opencode`, `cursor`) now read the value once at session start and reuse it for both the context deadline and the timeout reported in error messages and log lines — operators can grep container logs for the exact configured value
  - `NAIRI_MAX_SESSION_MS` and `EKSEC_MAX_SESSION_MS` are added to `BlockedEnvVars` so nairid-internal config does not leak into agent subprocesses. Existing harness env-filtering tests cover the new vars
  - Operational impact: defaults are unchanged (1h cap as before). Operators that want longer single-turn sessions can set e.g. `NAIRI_MAX_SESSION_MS=10800000` (3h) on the container env and restart nairid — no rebuild required

## [v0.0.112] - 2026-05-27

### Bugfixes

- Populate `cost_usd` for Codex platform model ids + fix cross-user OpenCode db lookup ([#211](https://github.com/nairiai/nairid/pull/211))
  - **Codex**: `services/pricing/codex.go` was keyed on OpenAI's public model names (`gpt-5`, `gpt-5-mini`, `gpt-5-codex`) but the Nairi platform exposes Codex models as dotted-minor ids (`gpt-5.4-mini`, `gpt-5.3-codex`, `gpt-5.5`, `gpt-5.5-pro`, `gpt-5.2-base`) and the Codex CLI reports those verbatim. `lookupCodexPricing` returned `(0, false)`, `omitempty` dropped the field, and every Codex assistant message landed with `cost_usd = NULL`. A new `^(gpt-N)\.\d+(-suffix)?$` normalisation step now folds platform ids onto the canonical OpenAI keys (`gpt-5.4-mini` → `gpt-5-mini`, `gpt-5.3-codex` → `gpt-5-codex`, etc.); unknown suffixes (`-pro`, `-base`) fall through to the existing prefix matcher → base-model pricing. Pricing values are unchanged
  - **OpenCode**: `runOpenCodeDB` shelled out to `opencode db --format json` via plain `exec.CommandContext`, so the OpenCode CLI resolved its SQLite path from the *caller's* `$HOME`. In managed-mode containers nairid runs as `ccagent` but the actual `opencode run` subprocess runs as `agentrunner`, so the post-turn lookup read an empty `/home/ccagent/.local/share/opencode/opencode.db` while the real session data lived in `/home/agentrunner/.local/share/opencode/opencode.db`. Result: every OpenCode assistant message went out with NULL cost, tokens, and model. Now routed through `clients.BuildAgentCommandWithContext`, which executes the lookup via `sudo -u agentrunner` with `HOME=/home/agentrunner` injected — the same mechanism the `opencode run` subprocess already goes through, so the two paths always agree on where the SQLite lives. Self-hosted mode stays direct
  - Also added `log.Warn` on every silent-fail branch in `fetchOpenCodeUsage` (empty/`unknown` session id, suspicious id, db query error, JSON parse error, zero rows, no cost & no tokens) so the next regression of this shape is visible in container logs

## [v0.0.111] - 2026-05-27

### Features

- Emit per-message cost on assistant messages ([#210](https://github.com/nairiai/nairid/pull/210))
  - Each CLI harness now extracts cost and token usage after a conversation turn finishes and attaches it to the outgoing `assistant_message_v1` payload, so the backend can persist `cost_usd`, `input_tokens`, `output_tokens`, `cache_read_tokens`, `cache_write_tokens`, and `model` on every `conversation_messages` row
  - Per-harness behaviour:
    - **Claude**: `total_cost_usd` comes from the final `result` event; tokens are taken from the result's `usage` rollup when present, else summed across per-`assistant`-event usage blocks
    - **Codex**: input / cached / output tokens summed across `turn.completed` events; cost is computed via a local pricing table in `services/pricing/codex.go` keyed by model id (kept in nairid so pricing updates ship with nairid and the backend stays a dumb persistence layer)
    - **OpenCode**: shells out to `opencode db --format json` after the subprocess exits to query the local SQLite database for assistant messages created during this run, then sums cost and tokens. Best-effort: on any failure the message is sent with NULL cost columns and the turn does not fail
    - **Cursor**: emits nothing; leaves all cost fields nil
  - Wire change is backward compatible — all new cost fields are `omitempty`, so a backend without the matching schema columns will ignore them. Depends on `presmihaylov/claudecontrol#938` which adds the columns and API surface
  - Pricing-table caveat: the Codex pricing in `services/pricing/codex.go` reflects public OpenAI pricing as of 2026-05; future price changes require a nairid release

## [v0.0.110] - 2026-05-19

### Bugfixes

- Prune stale refs on git fetch to recover from D/F conflicts ([#209](https://github.com/nairiai/nairid/pull/209))
  - `FetchOrigin` now runs `git fetch --prune origin` instead of plain `git fetch origin`, so any stale `refs/remotes/origin/*` whose upstream branch has been deleted are removed automatically during the fetch
  - Fixes a class of failure where renaming a branch upstream from `foo` to `foo/bar/baz` left the old `foo` ref on disk as a loose file, blocking creation of the new nested ref with a classic git directory/file (D/F) conflict (`unable to update local ref`). The error surfaced inside the worktree pool replenisher and inside synchronous `prepare Git environment` paths, which meant **every new conversation on the affected agent failed** until someone manually ran `git remote prune origin` inside the container
  - Added a regression test `TestFetchOrigin_PrunesStaleRefsOnDFConflict` that wires up a bare upstream, simulates the exact rename pattern that produced the production failure, and verifies recovery. The test fails (with the same production error message) when the fix is reverted
  - Operational impact: containers running pre-0.0.110 binaries that already have a stale leaf ref colliding with a new nested upstream branch will continue to require a one-time `git remote prune origin` inside the affected repo. Once on 0.0.110, the prune happens automatically on every fetch and the failure cannot recur

## [v0.0.109] - 2026-05-12

### Bugfixes

- Clean skills directory when zero skills are enabled ([#207](https://github.com/nairiai/nairid/pull/207))
  - `ProcessSkills` returned early when no skill files were present, **before** wiping the agent-specific skills directory (e.g. `~/.claude/skills`)
  - As a result, disabling the last skill on an agent left the previously extracted skills on disk and the agent kept loading them
  - Moved the empty check to **after** the cleanup so the directory is always reset to a fresh, empty state regardless of how many skills are enabled. Same fix applied to the Claude Code, OpenCode, and Codex skill processors
  - Partial unchecks (e.g. 5 → 4) already worked; this only affected the N → 0 case
  - Added regression tests for all three processors that seed a stale skill and assert it is removed when no skills are enabled

## [v0.0.108] - 2026-05-12

### Bugfixes

- Update default CLI models for codex and opencode ([#206](https://github.com/nairiai/nairid/pull/206))
  - The hardcoded daemon defaults pointed at models that no longer work in production
  - Codex defaulted to `gpt-5`, which is not supported under ChatGPT-account OAuth (the auth mode used by production deployments) and fails with HTTP 400: `"The 'gpt-5' model is not supported when using Codex with a ChatGPT account."`
  - OpenCode defaulted to `opencode/grok-code`, which is not in the OpenCode Zen catalog anymore
  - Replaced with verified-working defaults: codex → `gpt-5.5`, opencode → `opencode/claude-sonnet-4-6`
  - Inline comments in `validateModelForAgent` and README examples were updated to match
  - Scope: only affects containers that run `nairid` without an explicit `--model` flag — containers that already receive `--model` from `deploy.sh` are unchanged. Claude/cursor defaults are untouched

## [v0.0.107] - 2026-05-09

### Bugfixes

- Drop orphan worktrees when git refuses, accept `job_` prefix ([#205](https://github.com/nairiai/nairid/pull/205))
  - `CleanupOrphanedWorktrees` now falls back to `os.RemoveAll` when `git worktree remove --force` fails (e.g. when the bare repo's `.git/worktrees/` registry has been wiped or the worktree was never registered). Previously the function logged a warning and left the directory on disk; on every periodic cleanup tick the same orphan was re-discovered and re-skipped, causing tens of GB of orphan worktree directories to accumulate on long-lived agent containers
  - `CleanupStaleJobWorktrees` now scans both the legacy `j_*` and the current `job_*` prefixes. Without `job_*` support, broken worktrees on the post-rename naming convention were silently skipped
  - Adds three regression tests covering the fallback path, the kept-tracked path, and the new prefix support

## [v0.0.106] - 2026-05-04

### Bugfixes

- Pipe agent prompt via stdin on Windows to avoid `cmd.exe` truncation ([#204](https://github.com/nairiai/nairid/pull/204))
  - Fixes a Windows-only bug where Slack/Discord messages reached the Claude agent as empty content because `cmd.exe`'s batch-line interpreter truncated the `-p` argument at the first embedded newline
  - The bug surfaced on every Slack/Discord message (the sender header `[Sender: ...]\n\n<msg>` made the prompt multi-line) and on any user message containing newlines (Shift+Enter, code blocks, multi-line questions)
  - Introduces a build-tag-isolated `clients.ApplyPrompt` helper: on Unix, behaviour is byte-equivalent to before; on Windows, the prompt is delivered via `cmd.Stdin`, bypassing `cmd.exe`'s argument parsing entirely
  - Linux and macOS binaries are unchanged in this code path

## [v0.0.105] - 2026-04-27

### Features

- Per-agent namespace isolation for worktrees, state, and logs ([#203](https://github.com/nairiai/nairid/pull/203))
  - Multiple nairid instances on the same machine no longer corrupt each other's worktrees or state files
  - Each instance gets a unique namespace derived from `NAIRI_AGENT_ID`, `EKSEC_AGENT_ID`, or the sanitized repo identifier
  - Worktrees are scoped under `.eksec_worktrees/<namespace>/j_...`
  - State files are scoped under `.config/eksecd/instances/<namespace>/state.json`
  - Logs are scoped under `.config/eksecd/instances/<namespace>/logs/`
  - Directory lock prevents two instances with the same namespace from running concurrently
  - Legacy state.json is auto-migrated to the namespaced path on first upgrade
  - Extracted `SanitizeNamespace`, `ResolveInstanceNamespace`, `NamespacedInstanceDir`, `NamespacedStatePath`, `NamespacedLogsDir`, and `MigrateLegacyState` into focused, unit-tested functions

## [v0.0.104] - 2026-03-22

### Bugfixes

- Surface OpenCode API errors in error messages ([#200](https://github.com/nairiai/nairid/pull/200))
  - OpenCode API errors (e.g. authentication failures, rate limits) are now properly surfaced in agent error messages instead of being silently swallowed
  - Adds test coverage for error message extraction from OpenCode responses

## [v0.0.103] - 2026-03-20

### Bugfixes

- Kill entire process tree on timeout to prevent worker pool exhaustion ([#199](https://github.com/nairiai/nairid/pull/199))
  - When a CLI process times out, the entire process tree is now killed (not just the parent), preventing orphaned child processes from consuming worker pool slots
  - Adds process group management using `setpgid` to ensure all child processes are grouped and terminated together
  - Splits platform-specific process management into build-tagged files for proper Windows cross-compilation

## [v0.0.102] - 2026-03-17

### Bugfixes

- Fall back to WebSocket when HTTP message delivery fails ([#197](https://github.com/nairiai/nairid/pull/197))
  - When Cloudflare WAF or network issues block HTTP POST to the backend, messages are now delivered via WebSocket instead of being permanently lost
  - Introduced testable interfaces for HTTP and WebSocket message delivery

## [v0.0.101] - 2026-03-17

### Bugfixes

- Skip macOS metadata entries in skill ZIP extraction ([#196](https://github.com/nairiai/nairid/pull/196))
  - ZIP files created on macOS include `__MACOSX/` resource fork directories that broke single root directory detection
  - This caused skills to be double-nested, making them invisible to the agent
  - Also skip `.DS_Store` files during extraction

## [v0.0.100] - 2026-03-11

### Bugfixes

- Upgrade user_message to start_conversation when job not found locally ([#195](https://github.com/nairiai/nairid/pull/195))

### Documentation

- Rebrand README from eksec to Nairi

## [v0.0.99] - 2026-03-08

### Changes

- Rename binary from eksecd to nairid in build scripts and Makefile
- Remove truncation from progress payloads ([#194](https://github.com/nairiai/nairid/pull/194))
- Update README clone URL to nairid ([#193](https://github.com/nairiai/nairid/pull/193))

## [v0.0.98] - 2026-03-07

### Bugfixes

- Prevent message replay on agent restart ([#192](https://github.com/nairiai/eksecd/pull/192))
  - Move message acking from dispatch-time to after-processing for crash safety
  - Add RemoveQueuedMessagesForJob to clean up queued messages after job completion
  - Skip already-seen messages in the HTTP poller via dispatcher's IsMessageSeen check
  - Clean up orphaned and completed/failed job messages during recovery instead of replaying them
  - Stop persisting poller messages to local queue to prevent stale state.json entries

## [v0.0.97] - 2026-03-06

### Features

- Add real-time agent progress streaming ([#189](https://github.com/nairiai/eksecd/pull/189))
  - Stream intermediary progress events (tool calls, text output, reasoning, subagent activity) from CLI agents to the backend in real-time
  - Switch CLI clients from CombinedOutput to StdoutPipe with line reader for real-time NDJSON streaming
  - Add per-agent progress mappers normalizing CLI-specific events into a uniform AgentProgressPayload format
  - Add non-blocking progress queue in MessageSender with best-effort HTTP delivery

## [v0.0.96] - 2026-03-06

### Bugfixes

- Prevent goroutine leak in MessagePoller and MessageSender on WS reconnect ([#190](https://github.com/nairiai/eksecd/pull/190))
  - Stop old poller and sender goroutines before starting new ones when the WebSocket connection is re-established
  - Prevents unbounded goroutine growth during repeated reconnections

- Make outbound attachments dir group-writable for agentrunner ([#191](https://github.com/nairiai/eksecd/pull/191))
  - Set group-writable permissions on the outbound attachments directory so the agentrunner user can write files to it
  - Fixes attachment delivery failure when running as the unprivileged agentrunner user

## [v0.0.95] - 2026-03-06

### Features

- Add outbound attachment support for agent responses ([#188](https://github.com/nairiai/eksecd/pull/188))
  - Allow agents to send file attachments (images, documents) back to users alongside text responses
  - Files placed in the outbound attachments directory are automatically uploaded and delivered

### Improvements

- Persist dedup state to disk and increase TTL to 60min ([#187](https://github.com/nairiai/eksecd/pull/187))
  - Save message deduplication state to disk so it survives agent restarts
  - Increase dedup TTL from previous value to 60 minutes for better duplicate rejection

## [v0.0.94] - 2026-03-06

### Features

- Add HTTP message redundancy for agent communication ([#184](https://github.com/nairiai/eksecd/pull/184))
  - Add HTTP-based message sending alongside WebSocket for improved reliability
  - Messages are sent via both channels with deduplication on the receiving end
  - Provides fallback communication path when WebSocket connections are unstable

### Bugfixes

- Fix PR footer branding: nairid -> Nairi ([#186](https://github.com/nairiai/eksecd/pull/186))
  - Update PR description footer to use correct Nairi branding instead of old nairid name

## [v0.0.93] - 2026-03-05

### Bugfixes

- Preserve execute permissions when extracting skill ZIP files ([#185](https://github.com/nairiai/eksecd/pull/185))
  - Read file mode from ZIP entry instead of hardcoding 0644, preserving the execute bit for shell scripts
  - Add explicit chmod via sudo after tee write when permissions differ from default
  - Prevents agents from wasting a turn running `chmod +x` on freshly provisioned skill scripts

## [v0.0.92] - 2026-03-05

### Features

- Support configurable system prompt from backend ([#181](https://github.com/nairiai/eksecd/pull/181))
  - Accept optional `system_prompt` field in start conversation payload from the backend
  - When provided, use it as the base prompt and append repo context and mode instructions dynamically
  - Fall back to built-in default prompts when no custom prompt is specified

### Bugfixes

- Fix startup crash loop when GitHub token in git remote URL has expired ([#182](https://github.com/nairiai/eksecd/pull/182))
  - Apply latest GitHub token to git remote URL before validation on startup, preventing crash loops when the token baked into the URL from a previous session has expired

- Fix index.lock race in concurrent worktree creation ([#183](https://github.com/nairiai/eksecd/pull/183))
  - Add `mainRepoMu` mutex to serialize git operations (checkout, reset, clean) on the main repository
  - Prevent `.git/index.lock` conflicts between the pool replenisher and synchronous worktree creation

## [v0.0.91] - 2026-03-05

### Bugfixes

- Revert infrastructure-facing renames for backwards compat ([#180](https://github.com/nairiai/eksecd/pull/180))
  - Restore original `eksecd` binary name, environment variable prefixes, and branch naming to maintain backwards compatibility with existing infrastructure tooling and deployment scripts

## [v0.0.90] - 2026-03-05

### Refactoring

- Rename eksec/eksecd to nairi/nairid across codebase ([#178](https://github.com/nairiai/eksecd/pull/178))
  - Rename Go module from `eksecd` to `nairid`
  - Rename environment variables with `NAIRI_` prefix (backwards-compatible fallback to `EKSEC_` prefix)
  - Update default WebSocket API URL to `api.nairi.ai`
  - Update API key prefix validation to accept `nairid_` alongside legacy `eksecd_` and `ccagent_` prefixes
  - Update branch naming prefix from `eksecd/` to `nairid/`
  - Add backwards compatibility for `eksecd/` branch prefix in cleanup and pool reclaim functions
  - Update all system prompts and branding references

## [v0.0.89] - 2026-03-05

### Features

- Consume user metadata from restructured message payloads ([#179](https://github.com/nairiai/eksecd/pull/179))
  - Parse `sender_metadata` (name, email, platform) from incoming messages and prepend a `[Sender: ...]` header so agents can identify who sent each message in multi-user scenarios
  - Add multi-user context instructions to Slack system prompts
  - Clean Slack mrkdwn email formatting automatically

## [v0.0.88] - 2026-02-27

### Bugfixes

- Evict idle jobs from dispatcher to free worker pool slots ([#175](https://github.com/nairiai/eksecd/pull/175))
  - Detect and evict jobs that become idle while waiting in the dispatcher queue, preventing worker pool exhaustion when jobs are abandoned before being assigned a worker

## [v0.0.87] - 2026-02-22

### Improvements

- Improve PR title generation robustness ([#174](https://github.com/eksecai/eksecd/pull/174))
  - Rewrite PR title generation and update prompts with explicit good/bad examples and strict output constraints
  - Add `SanitizePRTitle()` post-processing function to strip markdown headers, bullets, quotes, preamble phrases, and leaked body content
  - Apply sanitization in all four title generation paths (create/update, regular/worktree)
  - Add comprehensive test coverage for title sanitization (21 test cases)

## [v0.0.86] - 2026-02-21

### Reverts

- Revert "Use remote MCP server URLs directly" ([#173](https://github.com/eksecai/eksecd/pull/173))
  - Reverts direct remote URL passthrough for MCP servers using SSE transport
  - MCP servers will again go through the HTTP POST proxy instead of connecting directly

## [v0.0.84] - 2026-02-18

### Bugfixes

- Fix OpenCode parser failing on first-run database migration ([#172](https://github.com/eksecai/eksecd/pull/172))
  - Handle case where OpenCode's sqlite database doesn't exist yet on first run, preventing parser initialization failures


## [v0.0.83] - 2026-02-18

### Features

- Add native Codex artifact provisioning support ([#171](https://github.com/eksecai/eksecd/pull/171))
  - Implement `CodexRulesProcessor` that builds `~/.codex/AGENTS.md` from rule files
  - Implement `CodexMCPProcessor` that writes `~/.codex/config.toml` in TOML format with `shell_environment_policy` set to never filter env vars
  - Implement `CodexProxiedMCPProcessor` for proxy-mode MCP config for Codex
  - Implement `CodexSkillsProcessor` that extracts skills to `~/.codex/skills/`
  - Add `github.com/pelletier/go-toml/v2` dependency for TOML serialization

## [v0.0.82] - 2026-02-15

### Bugfixes

- Fix env vars not applied in managed containers ([#169](https://github.com/eksecai/eksecd/pull/169))
  - Remove `IsSelfHosted()` guard from `fetchAndApplyEnvVars` so environment variables configured via the platform are fetched and applied to all agents, not just self-hosted ones.

## [v0.0.81] - 2026-02-15

### Features

- Fetch and apply container env vars on startup ([#168](https://github.com/eksecai/eksecd/pull/168))
  - On startup, self-hosted agents now fetch environment variables from the API (`/api/agents/env`) and apply them via EnvManager before artifact fetching.
  - Managed installations skip this step. Enables configuring agent environment variables through the platform without modifying container config.

## [v0.0.80] - 2026-02-15

### Bugfixes

- Fix divergent branches by resetting to origin ref ([#164](https://github.com/eksecai/eksecd/pull/164))
  - Replace `git pull --rebase` with `git fetch` + `git reset --hard origin/<branch>` to handle divergent branches caused by force pushes or rebases, preventing exit status 128 errors.
- Fix opencode text messages joined without newlines ([#167](https://github.com/eksecai/eksecd/pull/167))
  - Insert newline separators between consecutive text messages in OpenCode response parsing so multi-part responses don't get concatenated into a single unreadable block.

## [v0.0.79] - 2026-02-14

### Bugfixes

- Fix MCP proxy unreachable through secret proxy ([#166](https://github.com/eksecai/eksecd/pull/166))
  - Add `NO_PROXY`/`no_proxy` with MCP proxy hostname to agent process environment so MCP traffic bypasses the secret proxy and connects directly.
  - The secret proxy cannot resolve `mcp-proxy.internal` (only in eksecd container's `/etc/hosts`), causing 502 errors when MCP requests were routed through it.

## [v0.0.78] - 2026-02-14

### Features

- Add MCP proxy support via AGENT_MCP_PROXY ([#165](https://github.com/eksecai/eksecd/pull/165))
  - When `AGENT_MCP_PROXY` is set, eksecd fetches MCP server configs from the proxy's `/servers` endpoint and writes HTTP-based MCP URLs into agent config files instead of spawning local stdio MCP server processes.
  - Supports both Claude Code (`type: "http"` in `.claude.json`) and OpenCode (`type: "remote"` in `opencode.json`) agent types.
  - Skip MCP config artifact downloads when proxy is enabled since the proxy handles server lifecycle.
  - Update default backend URL to api.eksec.ai.

## [v0.0.77] - 2026-02-13

### Bugfixes

- Fix git pull failing on divergent branches ([#163](https://github.com/eksecai/eksecd/pull/163))
  - Add `--rebase` flag to `git pull` in both `PullLatest()` and `PullLatestInWorktree()` to handle divergent branches gracefully instead of failing with exit status 128.

## [v0.0.76] - 2026-02-10

### Bugfixes

- Reduce GitHub API calls in idle job checker ([#162](https://github.com/eksecai/eksecd/pull/162))
  - Remove `HasExistingPR` guard from `CheckPRStatus`: call `GetPRState` directly and treat "no pull requests found" as `no_pr`. Saves 1 API call per job per idle check cycle.
  - Cache "no PR" result: store `PullRequestID="none"` in JobData so future idle checks skip GitHub API entirely for jobs without PRs.
  - Eliminates ~280 API calls/minute for orgs with many tracked jobs across containers.

## [v0.0.75] - 2026-02-10

### Bugfixes

- Fix rate limit retry in worktree operations and reduce redundant GitHub API calls
  - Add rate limit backoff extension (10min) to `executeWithRetryInDir`, matching `executeWithRetry` behavior. Previously worktree PR operations only retried for 2 minutes on rate limit errors.
  - Skip redundant `HasExistingPR` and `GetCurrentBranch` API calls in PR footer validation when the caller already knows a PR exists. Saves 2-3 GitHub API calls per job.

## [v0.0.74] - 2026-02-10

### Bugfixes

- Extend retry backoff to 10 minutes for GitHub API rate limit errors
  - Network errors (timeout, dial tcp) keep the existing 2-minute retry window
  - Rate limit errors now dynamically extend backoff to MaxInterval=60s, MaxElapsedTime=10min on first detection
  - Fixes jobs still failing after v0.0.73 because 2-minute window was too short for GitHub rate limit resets

## [v0.0.73] - 2026-02-10

### Bugfixes

- Handle GitHub API rate limit errors with retry backoff ([#161](https://github.com/eksecai/eksecd/pull/161))
  - Add rate limit error patterns (`rate limit`, `secondary rate limit`, `abuse detection`) to `isRecoverableGHError()`
  - Previously, rate limit errors were treated as permanent failures; now they trigger exponential backoff retry (2s→30s over 2min)

## [v0.0.72] - 2026-02-10

### Bugfixes

- Fix PR footer detection to prevent duplicate footers ([#160](https://github.com/eksecai/eksecd/pull/160))

## [v0.0.71] - 2026-02-10

### Bugfixes

- Fix job failure when pool worktree becomes invalid after container restart ([#155](https://github.com/eksecai/eksecd/pull/155))
  - Add `WorktreeExists()` validation in `Acquire()` before attempting `git worktree move`
  - After container restarts, pool directories persist on the volume but `.git/worktrees/` entries are lost, causing `git worktree move` to fail with "is not a working tree"
  - New `ErrWorktreeInvalid` sentinel error allows graceful fallback to synchronous worktree creation instead of hard-failing the job
  - Fix `cleanupFailedWorktree` to fall back to `os.RemoveAll` when `git worktree remove` fails on unregistered worktrees

## [v0.0.70] - 2026-02-09

### Bugfixes

- Fix file edits being reverted on session exit in self-hosted mode ([#154](https://github.com/eksecai/eksecd/pull/154))
  - Use `--dangerously-skip-permissions` instead of `--permission-mode bypassPermissions` for Claude CLI
  - The latter caused Claude Code to revert all file edits when the process exited, resulting in empty worktrees and no PRs

## [v0.0.69] - 2026-02-09

### Bugfixes

- Fix startup deadlock: close initialFillDone channel after worktree pool fill ([#153](https://github.com/eksecai/eksecd/pull/153))
  - The WaitForInitialFill() channel was never signaled, causing the main thread to block indefinitely
  - Prevented WebSocket connection, job recovery, and all post-startup initialization
- Fix flaky TestMultipleJobsProcessInParallel test ([#153](https://github.com/eksecai/eksecd/pull/153))
  - Race condition where cleanup could close channel before test sent final messages

## [v0.0.68] - 2026-02-09

### Bugfixes

- Fix git index.lock race condition between worktree pool fill and job recovery on startup ([#152](https://github.com/eksecai/eksecd/pull/152))
  - Added WaitForInitialFill() to serialize pool initialization before job recovery
  - Prevents concurrent git reset --hard operations competing for .git/index.lock

## [v0.0.67] - 2026-02-08

### Changes

- Update and trim system prompt copy ([#151](https://github.com/eksecai/eksecd/pull/151))

## [v0.0.66] - 2026-02-08

### Changes

- Replace OpenCode rules with AGENTS.md approach ([#149](https://github.com/eksecai/eksecd/pull/149))
  - OpenCode now reads rules from a single `~/.config/opencode/AGENTS.md` file instead of `opencode.json` with glob patterns
  - Rules are rendered with `# Rules` header, `## <title>` sections with descriptions and body content
  - Front matter (title, description) is extracted and stripped from rule files
  - Adds `ReadRuleBody()` function that returns title, description, and body
  - Cleans up old `opencode.json` and `rules/` directory artifacts from previous approach

### Bugfixes

- Fix: recover valid responses when CLI crashes without result event ([#150](https://github.com/eksecai/eksecd/pull/150))
  - Recovers valid Claude responses when CLI exits non-zero but produced valid assistant messages without a final result JSON event
  - Prevents intermittent "failed to continue Claude session" errors where valid responses were being discarded

## [v0.0.65] - 2026-02-07

### Changes

- Remove all token refresh logic from ccagent ([#147](https://github.com/eksecai/eksecd/pull/147))
  - Backend is now the sole OAuth token refresh authority
  - Removes `RefreshToken()` API client method, `startTokenMonitoringRoutine()`, `handleRefreshToken()` handler
  - Removes `MessageTypeRefreshToken` constant and `RefreshTokenPayload`
  - Renames `FetchAndRefreshAgentTokens()` to `FetchAndSetAgentToken()` then removes it as dead code
  - Eliminates race condition where multiple components independently refreshed tokens

### Bugfixes

- Fix permission bug causing container crash loops ([#148](https://github.com/eksecai/eksecd/pull/148))

## [v0.0.60] - 2026-02-04

### Bugfixes

- Migrate from deprecated socket.io client libraries to monorepo ([#141](https://github.com/eksecai/eksecd/pull/141))
  - Fixes critical race condition panic: `sync/atomic: store of inconsistently typed value into Value`
  - Migrates from `engine.io-client-go@v1.1.0` and `socket.io-client-go@v1.1.0` to unified monorepo packages
  - The monorepo uses type-safe generic atomic types preventing this class of bugs at compile time
  - Related issue: https://github.com/zishang520/engine.io-client-go/issues/14

## [v0.0.59] - 2026-02-04

### Bugfixes

- Fix worktree cross-pollination by resetting main repo before creation ([#140](https://github.com/eksecai/eksecd/pull/140))
  - Prevents newly created worktrees from picking up changes from other branches
  - Resets main repository to default branch before worktree creation
  - Applies to both synchronous worktree creation and worktree pool replenishment
  - Properly propagates errors instead of silently continuing on failure

- Cleanup existing worktree when duplicate jobID received ([#139](https://github.com/eksecai/eksecd/pull/139))
  - Handles cases where start_conversation is sent multiple times for the same job
  - Cleans up existing worktree before creating a new one for the same jobID
  - Prevents resource leaks from duplicate job handling

## [v0.0.58] - 2026-02-03

### Bugfixes

- Fix binary compatibility with Alpine/musl-based containers
  - Build release binaries with CGO_ENABLED=0 for static linking
  - Fixes "required file not found" errors on Alpine Linux
  - Ensures eksecd works in Docker containers using musl libc

## [v0.0.57] - 2026-02-03

### Bugfixes

- Processor exits on job failure to prevent worker pool exhaustion ([#136](https://github.com/eksecai/eksecd/pull/136))
  - Fixes issue where failed jobs could exhaust the worker pool
  - Ensures processor properly exits on job failure
  - Improves system stability and resource management

## [v0.0.56] - 2026-02-01

### Features

- Add message deduplication to JobDispatcher ([#135](https://github.com/eksecai/eksecd/pull/135))
  - Prevents duplicate messages from being processed multiple times
  - Tracks seen message IDs with a 5-minute TTL for deduplication
  - Automatic cleanup of expired entries to prevent memory leaks
  - Improves reliability in scenarios with message retransmissions

## [v0.0.55] - 2026-02-01

### Bugfixes

- Fix opencode.json permission denied for agentrunner user ([#134](https://github.com/eksecai/eksecd/pull/134))
  - Fixes file permission issue when writing opencode.json and rules in process isolation mode
  - Ensures configuration files are written to the correct user's home directory

## [v0.0.54] - 2026-02-01

### Bugfixes

- Fix bug with parallel work trees ([#133](https://github.com/eksecai/eksecd/pull/133))
  - Adds a dispatcher layer for proper job-to-worktree routing
  - Fixes race conditions when multiple jobs run concurrently across worktrees

## [v0.0.53] - 2026-02-01

### Refactoring

- Rebrand to eksec in all prompts ([#126](https://github.com/eksecai/eksecd/pull/126))
  - Updates all user-facing prompt text from ccagent to eksec branding
- Rename ccagent to eksec across codebase ([#127](https://github.com/eksecai/eksecd/pull/127))
  - Renames binary from ccagent to eksecd
  - Updates config directory from ~/.config/ccagent/ to ~/.config/eksecd/
  - Changes environment variables from CCAGENT_* to EKSEC_* prefix
  - Updates all internal references and documentation
- Rename eksec to eksecd across codebase ([#128](https://github.com/eksecai/eksecd/pull/128))
  - Finalizes binary and package naming to eksecd
  - Ensures consistent naming across all code paths

## [v0.0.52] - 2026-01-31

### Bugfixes

- Add 1-hour timeout to all CLI agent session executions ([#124](https://github.com/presmihaylov/eksecd/pull/124))
  - Enforces a 1-hour timeout on all CLI agent sessions (Claude, Codex, Cursor, OpenCode)
  - Prevents runaway sessions from blocking agent resources indefinitely
  - Moves timeout responsibility from the generic process layer to each client implementation
  - Improves system reliability in production multi-agent deployments

## [v0.0.51] - 2026-01-31

### Features

- Add worktree pool for fast job assignment ([#104](https://github.com/presmihaylov/eksecd/pull/104))
  - Pre-creates a pool of git worktrees for instant job assignment
  - Eliminates worktree creation latency when new jobs arrive
  - Manages worktree lifecycle with automatic cleanup and replenishment
  - Includes comprehensive test coverage for pool operations

### Bugfixes

- Replace bufio.Scanner with bufio.Reader to eliminate token-too-long errors ([#107](https://github.com/presmihaylov/eksecd/pull/107))
  - Switches from Scanner to Reader for Claude output parsing
  - Removes the 64KB line length limitation that caused token-too-long errors
  - Simplifies message parsing logic with cleaner implementation
  - Improves reliability when handling large tool results

## [v0.0.50] - 2026-01-27

### Features

- Add X-AGENT-ID header to artifacts API calls ([#106](https://github.com/presmihaylov/eksecd/pull/106))
  - Includes agent identification in artifact API requests
  - Enables server-side tracking of which agent uploaded artifacts
  - Improves observability for multi-agent deployments

### Bugfixes

- Fix OpenCode directory permissions for agentrunner user ([#105](https://github.com/presmihaylov/eksecd/pull/105))
  - Fixes MCP config directory creation with proper ownership for non-root users
  - Ensures permissions and rules processors use correct user paths
  - Resolves directory permission errors in managed execution mode

## [v0.0.48] - 2026-01-24

### Features

- Add concurrent job processing with git worktrees ([#83](https://github.com/presmihaylov/eksecd/pull/83))
  - Enables agents to process multiple jobs simultaneously using isolated git worktrees
  - Each concurrent job runs in its own worktree with separate branches
  - Improves throughput for repositories with multiple pending tasks
  - Maintains isolation between concurrent job executions

## [v0.0.47] - 2026-01-21

### Bugfixes

- Fix parsing failure for large MCP tool results ([#82](https://github.com/presmihaylov/eksecd/pull/82))
  - Adds handler for large `text` fields in `tool_use_result` arrays
  - MCP tools (like `mcp__postgres__query`) return results in a different format than regular tools
  - Truncates text fields over 100KB to prevent bufio.Scanner "token too long" errors
  - Fixes parsing failures when postgres queries return large result sets (100MB+)

## [v0.0.46] - 2026-01-21

### Bugfixes

- Set umask 002 when spawning agent processes in managed mode ([#81](https://github.com/presmihaylov/eksecd/pull/81))
  - Wraps agent commands in bash with umask 002 for group-writable file permissions
  - Enables eksecd to delete files created by agent during git clean operations
  - Fixes "Permission denied" errors on git operations with agentrunner-created files

## [v0.0.45] - 2026-01-20

### Bugfixes

- Fix: write .claude.json as target user via sudo ([#80](https://github.com/presmihaylov/eksecd/pull/80))
  - Writes .claude.json configuration file with proper ownership when running as non-root
  - Uses sudo to ensure file is created with target user permissions
  - Fixes permission issues when deploying MCP server configurations

## [v0.0.44] - 2026-01-20

### Bugfixes

- Fix deploy artifacts to agent user's home directory ([#79](https://github.com/presmihaylov/eksecd/pull/79))
  - Deploys MCP servers, rules, permissions, and skills to the agent user's home directory
  - Ensures proper file ownership and permissions for agent processes
  - Improves reliability when running agents as non-root users

## [v0.0.43] - 2026-01-20

### Features

- Add process isolation support for agent execution ([#77](https://github.com/presmihaylov/eksecd/pull/77))
  - Enables process isolation for running multiple agent instances
  - Provides better resource isolation and security boundaries
  - Supports isolated execution environments for agent processes
  - Adds comprehensive test coverage for process isolation

### Bugfixes

- Fix extractSessionID to handle non-JSON output before session data ([#76](https://github.com/presmihaylov/eksecd/pull/76))
  - Properly handles Claude Code output that contains non-JSON content before session data
  - Improves parsing reliability when output includes warnings or other text
  - Adds test coverage for edge cases in session ID extraction

## [v0.0.42] - 2026-01-16

### Bugfixes

- Fix checkout remote branch on container redeploy ([#73](https://github.com/presmihaylov/eksecd/pull/73))
  - Properly checks out the remote branch when containers are redeployed
  - Ensures agents start on the correct branch after container restart
  - Improves reliability for container orchestration workflows

- Fix parsing failure for large tool_result outputs ([#75](https://github.com/presmihaylov/eksecd/pull/75))
  - Resolves parsing issues when tool results contain very large outputs
  - Improves handling of buffer sizes for tool result processing
  - Enhances stability for operations with verbose tool outputs

## [v0.0.41] - 2026-01-11

### Bugfixes

- Increase buffer size to 4MB for handling large tool outputs
  - Fixes issues with processing large responses from Claude Code
  - Prevents buffer overflow errors during heavy tool usage
  - Improves reliability for complex operations with verbose output

- Handle detached HEAD state in GetCurrentBranch ([#72](https://github.com/presmihaylov/eksecd/pull/72))
  - Properly handles repositories in detached HEAD state
  - Prevents errors when working with specific commits instead of branches
  - Improves robustness of branch detection logic

## [v0.0.40] - 2026-01-08

### Features

- Add --repo flag to decouple repo from PWD ([#71](https://github.com/presmihaylov/eksecd/pull/71))
  - Enables specifying repository path via --repo flag
  - Decouples repository location from current working directory
  - Improves flexibility for running agents from any directory
  - Useful for scripts and automation that manage multiple repositories

## [v0.0.39] - 2026-01-07

### Features

- Add X-AGENT-ID header with environment variable support ([#70](https://github.com/presmihaylov/eksecd/pull/70))
  - Adds X-AGENT-ID header to API requests for agent identification
  - Supports EKSEC_AGENT_ID environment variable for custom agent IDs
  - Improves agent tracing and debugging capabilities

### Bugfixes

- Extract results from tool_use messages when no text response ([#68](https://github.com/presmihaylov/eksecd/pull/68))
  - Fixes handling of API responses that contain only tool_use blocks
  - Properly extracts results from tool_use message content
  - Improves reliability of agent response processing

- Simplify PR title prompts for smaller model compatibility ([#69](https://github.com/presmihaylov/eksecd/pull/69))
  - Streamlines PR title generation prompts for better compatibility
  - Improves support for smaller language models
  - Reduces prompt complexity while maintaining quality

- Handle empty repository on startup gracefully ([#67](https://github.com/presmihaylov/eksecd/pull/67))
  - Fixes crash when starting agent on empty repositories
  - Adds graceful handling of repositories without commits
  - Improves agent startup reliability

## [v0.0.38] - 2026-01-01

### Features

- Add permissions processor to enable yolo mode for OpenCode ([#66](https://github.com/presmihaylov/eksecd/pull/66))
  - Adds new permissions processor to enable yolo mode for OpenCode client
  - Allows OpenCode agents to run with fewer confirmation prompts
  - Improves agent autonomy and workflow efficiency

## [v0.0.37] - 2026-01-01

### Features

- Add skills support for coding agents ([#65](https://github.com/presmihaylov/eksecd/pull/65))
  - Enables skills loading from repository configuration
  - Supports custom skill definitions for enhanced agent capabilities
  - Allows agents to utilize specialized skills during conversations
  - Improves agent flexibility and extensibility for various use cases

## [v0.0.36] - 2025-12-28

### Bugfixes

- Transform MCP configs for OpenCode compatibility ([#64](https://github.com/presmihaylov/eksecd/pull/64))
  - Fixes MCP server configuration handling for OpenCode client
  - Transforms MCP config format to be compatible with OpenCode
  - Ensures proper MCP server integration across both Claude Code and OpenCode clients

## [v0.0.35] - 2025-12-28

### Features

- Add MCP server configuration support ([#63](https://github.com/presmihaylov/eksecd/pull/63))
  - Enables configuration of MCP (Model Context Protocol) servers for agents
  - Supports defining custom MCP servers in repository configuration
  - Allows agents to interact with external tools and data sources via MCP
  - Includes comprehensive test coverage for MCP processor

## [v0.0.34] - 2025-12-28

### Improvements

- Store Claude Code rules in ~/.claude/rules ([#62](https://github.com/presmihaylov/eksecd/pull/62))
  - Moves rule storage location to ~/.claude/rules directory
  - Aligns with Claude Code's standard rules location
  - Improves compatibility with Claude Code's rules management

## [v0.0.33] - 2025-12-28

### Improvements

- Simplify OpenCode rules and add cleanup ([#61](https://github.com/presmihaylov/eksecd/pull/61))
  - Streamlines OpenCode rules processing for better maintainability
  - Adds cleanup functionality for temporary rule files
  - Improves code organization and reduces complexity

## [v0.0.32] - 2025-12-27

### Features

- Add agent-specific rules processing ([#60](https://github.com/presmihaylov/eksecd/pull/60))
  - Enables processing of agent-specific CLAUDE.md rules from repository
  - Supports custom agent behavior configuration per repository
  - Allows repository owners to define agent-specific instructions and constraints
  - Enhances flexibility for repository-level agent customization

## [v0.0.31] - 2025-12-27

### Features

- Add agent artifacts API support ([#59](https://github.com/presmihaylov/eksecd/pull/59))
  - Enables agents to upload and manage artifacts via API
  - Supports storing and retrieving files generated during agent sessions
  - Provides foundation for artifact sharing between agents and users

### Improvements

- Increase job inactivity timeout to 25h ([#58](https://github.com/presmihaylov/eksecd/pull/58))
  - Extends job inactivity timeout from previous limit to 25 hours
  - Prevents premature job termination for long-running tasks
  - Improves reliability for complex, time-consuming operations

## [v0.0.30] - 2025-12-26

### Features

- Add model flag support for Claude agent ([#57](https://github.com/presmihaylov/eksecd/pull/57))
  - Enables model selection via --model flag for Claude client
  - Allows specifying different Claude models (e.g., claude-sonnet-4-5-20250514)
  - Provides flexibility in choosing model based on task requirements

## [v0.0.29] - 2025-12-25

### Bugfixes

- Handle non-JSON opencode output as raw error ([#56](https://github.com/presmihaylov/eksecd/pull/56))
  - Properly handles error responses from OpenCode that aren't valid JSON
  - Returns raw output as error message for better debugging
  - Improves reliability when working with OpenCode client

## [v0.0.28] - 2025-12-24

### Improvements

- Consolidate model flags into --model ([#53](https://github.com/presmihaylov/eksecd/pull/53))
  - Simplifies CLI by replacing multiple model flags with a single --model flag
  - Improves developer experience with cleaner command syntax
  - Reduces flag complexity for model selection

## [v0.0.27] - 2025-12-24

### Features

- Add support for OpenCode client ([#48](https://github.com/presmihaylov/eksecd/pull/48))
  - Integrates OpenCode as a new supported AI coding client
  - Expands agent compatibility with additional coding assistants
  - Provides seamless integration for OpenCode users

- Add automatic PR title trimming ([#49](https://github.com/presmihaylov/eksecd/pull/49))
  - Automatically trims PR titles that exceed GitHub's character limit
  - Prevents PR creation failures due to overly long titles
  - Improves reliability of automated PR workflows

- Show the correct platform in PR description footer ([#51](https://github.com/presmihaylov/eksecd/pull/51))
  - Displays the actual platform (Slack, Discord) in PR footers
  - Improves traceability of PR origins
  - Enhances multi-platform integration clarity

- Skip token operations for self-hosted ([#52](https://github.com/presmihaylov/eksecd/pull/52))
  - Skips unnecessary token operations in self-hosted deployments
  - Reduces overhead for self-managed installations
  - Improves startup performance for self-hosted agents

### Bugfixes

- Increase API client timeout to 60s ([#50](https://github.com/presmihaylov/eksecd/pull/50))
  - Extends API client timeout from default to 60 seconds
  - Prevents timeout errors during slow API responses
  - Improves reliability for complex operations

## [v0.0.26] - 2025-12-19

### Bugfixes

- Abandon job when remote branch deleted ([#47](https://github.com/presmihaylov/eksecd/pull/47))
  - Automatically detects when a remote branch has been deleted
  - Gracefully abandons jobs that can no longer be completed
  - Prevents agents from getting stuck on deleted branches
  - Improves resource utilization by freeing up workers promptly

## [v0.0.25] - 2025-12-02

### Improvements

- Increase response limit and add context guidelines ([#45](https://github.com/presmihaylov/eksecd/pull/45))
  - Expands response limits for more detailed agent outputs
  - Adds context guidelines for improved response quality
  - Enhances user experience with more comprehensive answers

- Reduce system prompt char limit to 800 ([#46](https://github.com/presmihaylov/eksecd/pull/46))
  - Optimizes system prompt length for better performance
  - Reduces token overhead while maintaining functionality
  - Improves efficiency of agent initialization

## [v0.0.24] - 2025-11-30

### Features

- Add ask/execute mode to control file edits ([#43](https://github.com/presmihaylov/eksecd/pull/43))
  - Introduces ask/execute mode for controlled file editing operations
  - Allows users to review and approve file changes before they are applied
  - Enhances safety and control over agent-initiated file modifications

## [v0.0.23] - 2025-11-29

### Bugfixes

- Return message instead of error on no response ([#42](https://github.com/presmihaylov/eksecd/pull/42))
  - Improves handling of cases where Claude returns no response
  - Returns informative message instead of throwing error
  - Enhances robustness for edge cases in conversation handling

## [v0.0.22] - 2025-11-29

### Features

- Add PR template support to descriptions ([#41](https://github.com/presmihaylov/eksecd/pull/41))
  - Supports custom PR description templates for enhanced pull request workflows
  - Enables teams to standardize PR formatting and content
  - Improves consistency across repository contributions

## [v0.0.21] - 2025-11-16

### Bugfixes

- Fix: Collect all assistant messages in conversation response ([#38](https://github.com/presmihaylov/eksecd/pull/38))
  - Ensures all assistant messages are properly collected in multi-turn conversations
  - Fixes message loss issues in conversation responses
  - Improves reliability of conversation handling

## [v0.0.20] - 2025-11-08

### Features

- Add support for codex ([#37](https://github.com/presmihaylov/eksecd/pull/37))
  - Integrates codex functionality for enhanced code analysis
  - Expands agent capabilities with advanced code understanding
  - Improves code-related task performance

### Improvements

- Add skill-creator from anthropics/skills
  - Includes skill-creator skill for creating custom skills
  - Enables users to extend agent capabilities
  - Provides guided workflow for skill development

## [v0.0.19] - 2025-10-29

### Bugfixes

- Always sync token to environment manager ([#34](https://github.com/presmihaylov/eksecd/pull/34))
  - Ensures OAuth tokens are always synchronized to the environment manager
  - Fixes token sync inconsistencies that could cause authentication failures
  - Improves reliability of token management across agent lifecycle
  - Enhances stability for long-running agent instances

## [v0.0.18] - 2025-10-29

### Features

- Refresh tokens before conversations ([#33](https://github.com/presmihaylov/eksecd/pull/33))
  - Ensures OAuth tokens are refreshed before starting new conversations
  - Prevents mid-conversation authentication failures
  - Improves reliability for long-running agents
  - Enhances user experience with seamless authentication

### Improvements

- Decouple token monitoring from socketio retry ([#32](https://github.com/presmihaylov/eksecd/pull/32))
  - Separates token refresh logic from WebSocket connection management
  - Improves system reliability and error handling
  - Reduces coupling between authentication and communication layers
  - Enhances maintainability of token monitoring logic

## [v0.0.17] - 2025-10-29

### Features

- Add token management with auto-refresh ([#31](https://github.com/presmihaylov/eksecd/pull/31))
  - Implements automatic OAuth token refreshing
  - Improves authentication reliability
  - Reduces manual token management overhead
  - Enhances long-running agent stability

## [v0.0.16] - 2025-10-28

### Features

- Add thread context support for conversations ([#30](https://github.com/presmihaylov/eksecd/pull/30))
  - Implements thread context tracking for multi-turn conversations
  - Improves conversation continuity and context management
  - Enhances agent's ability to maintain conversation state
  - Enables better handling of complex, multi-message interactions

## [v0.0.15] - 2025-10-23

### Features

- Add EKSEC_CONFIG_DIR environment variable ([#28](https://github.com/presmihaylov/eksecd/pull/28))
  - Allows custom configuration directory path
  - Improves deployment flexibility
  - Enables better multi-instance management

### Bugfixes

- Fix parsing of claude responses with large images
  - Resolves issues with handling large image attachments
  - Improves response parsing stability
  - Enhances reliability for image-heavy workflows
- Reduce Socket.IO reconnect max backoff to 10s ([#29](https://github.com/presmihaylov/eksecd/pull/29))
  - Faster reconnection during network issues
  - Reduces downtime during connectivity problems
  - Improves overall agent responsiveness

## [0.0.14] - 2025-10-16

### Features

- Add attachment support with magic bytes ([#26](https://github.com/presmihaylov/eksecd/pull/26))
  - Implements automatic file type detection using magic bytes
  - Supports attachments in agent communication
  - Enhances file handling capabilities

### Bugfix

- Prevent job recovery on socket reconnect ([#27](https://github.com/presmihaylov/eksecd/pull/27))
  - Fixes duplicate job recovery attempts during reconnection
  - Ensures clean reconnection without state conflicts
  - Improves stability during network interruptions

## [0.0.13] - 2025-10-14

### Improvements

- Extend job inactivity timeout to 24 hours ([#23](https://github.com/presmihaylov/eksecd/pull/23))
  - Jobs now remain active for 24 hours instead of 1 hour
  - Prevents premature job termination for long-running tasks
  - Improves reliability for extended coding sessions
- Prevent reconnect blocking by persisting worker pools ([#24](https://github.com/presmihaylov/eksecd/pull/24))
  - Worker pools now persist across socket reconnections
  - Eliminates blocking during reconnection events
  - Ensures continuous operation without interruption

## [0.0.12] - 2025-10-12

### Features

- Add message queue for reliable reconnection ([#22](https://github.com/presmihaylov/eksecd/pull/22))
  - Implements message queue to prevent message loss during reconnection
  - Ensures reliable message delivery with automatic retry mechanism
  - Dramatically improves agent stability and reliability during network interruptions

### Documentation

- Add comprehensive release process documentation
  - Detailed release guide in docs/release_eksecd.md
  - Step-by-step instructions for version bumping and changelog updates
  - Release notes template with emoji formatting examples
  - Troubleshooting section and complete workflow documentation

## [0.0.11] - 2025-10-12

### Features

- Add persistent state with job restoration ([#20](https://github.com/presmihaylov/eksecd/pull/20))
  - Implements state persistence across agent restarts
  - Automatic job restoration on startup
  - Enhanced recovery handling for interrupted tasks
- Add startup logging for config and environment ([#19](https://github.com/presmihaylov/eksecd/pull/19))
  - Improved visibility into agent configuration at startup
  - Environment variable logging for debugging
- Support custom release notes in build script
  - Build script now accepts custom release notes from `/tmp/release_notes.md`

### Documentation

- Add Claude Control context to prompts ([#18](https://github.com/presmihaylov/eksecd/pull/18))
  - Enhanced prompt templates with Claude Control-specific context

## [0.0.3] - 2025-08-22

### Bugfix

- Set the env variables in program env when reloading

## [0.0.2] - 2025-08-17

### Documentation

- Add project overview and architecture guide ([#1](https://github.com/your-org/eksecd/issues/1))

### Refactor

- Improve session context and clean Git methods ([#2](https://github.com/your-org/eksecd/issues/2))

## [0.0.1] - 2025-08-12

### Features

- Testing
- Generate PR titles with git-cliff conventions out of the box
- Add homebrew installation
- Initial eksecd release

### Miscellaneous Tasks

- Fix release script
- Update readme
- Update readme

<!-- generated by git-cliff -->