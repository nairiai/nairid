# nairid release process

This page describes how to release nairid: bump the version, update the changelog, build the binaries, create the GitHub release and update the Homebrew formula.

## Prerequisites

- Go 1.26 or newer (the exact version is in `go.mod`)
- GitHub CLI (`gh`), installed and logged in. Check with `gh auth status`
- Write access to the nairiai/nairid repository, over SSH

Install Go from [go.dev/dl](https://go.dev/dl/) if it is missing, and make sure it is in your `PATH`:

```bash
export PATH=$PATH:/usr/local/go/bin
go version
```

## Step-by-step instructions

### 1. Clone the repository

```bash
TEMP_DIR=$(mktemp -d)
git clone git@github.com:nairiai/nairid.git $TEMP_DIR/nairid
cd $TEMP_DIR/nairid
```

### 2. Find the changes since the last release

Release tags have no `v` prefix, for example `0.0.156`. Some old tags do, and there is also a `latest` tag, so take the last version from the releases and not from a sorted list of tags.

```bash
LAST_VERSION=$(gh release view --json tagName -q .tagName)

git log $LAST_VERSION..HEAD --oneline

# Full commit messages
git log $LAST_VERSION..HEAD --pretty=format:"%s%n%b" --reverse

# One commit in detail
git show <commit-hash> --stat
```

Look for features, bug fixes, breaking changes, changes to nairid's files and folders, and the pull request numbers.

### 3. Choose the version bump

- **Patch (0.0.X to 0.0.X+1)**: bug fixes, small improvements, documentation
- **Minor (0.X.0 to 0.X+1.0)**: new features without breaking changes
- **Major (X.0.0 to X+1.0.0)**: breaking changes, major rewrites

### 4. Bump the version

```bash
make version-patch   # most common
make version-minor
make version-major

cat core/VERSION
```

This changes `core/VERSION`.

### 5. Update CHANGELOG.md

Add a section for the version at the top of the file. The heading has a `v` prefix and the date. Use only the groups that the release needs, describe each change from the user's side, and link its pull request.

```markdown
## [v0.0.156] - 2026-12-26

### Bugfixes

- When Claude ends without an answer, the thread now names the reason ([#349](https://github.com/nairiai/nairid/pull/349))

### Improvements

- ...

### Upgrade and rollback

- Nothing changes in nairid's files and folders. To go back, use 0.0.155
```

Under "Upgrade and rollback", say what changes on the user's machine and which version to go back to.

### 6. Merge the version bump

```bash
git switch -c release-v$(cat core/VERSION)
git add core/VERSION CHANGELOG.md
git commit -m "chore: release v$(cat core/VERSION) and update changelog"
git push -u origin HEAD
gh pr create --fill
```

GitHub refuses direct pushes to `main`. When the pull request is merged, build from the merged commit:

```bash
git switch main
git pull
```

### 7. Write the release notes

Put the notes in `/tmp/release_notes.md`. Use the text of the changelog section without its version heading. The release title is added by the script.

If the file is missing, the script uses a one-line default. If it is left over from an earlier release, the script uses it as it is, so always write it again.

### 8. Build and publish

```bash
make release
```

This runs `scripts/build_binaries.sh`, which:

1. Reads the version from `core/VERSION`
2. Builds five binaries: `windows/amd64`, `darwin/amd64`, `darwin/arm64`, `linux/amd64` and `linux/arm64` (`amd64` is named `x86_64` in the file names)
3. Creates a SHA256 checksum file for each binary
4. Creates and pushes the version tag (`X.X.X`), and moves the `latest` tag to it
5. Creates the GitHub release with the notes, the binaries and the checksums

If the version tag already exists, the script deletes it and creates it again.

### 9. Verify the release

```bash
gh release view $(cat core/VERSION)
```

Check that:

- All 5 binaries and their 5 checksum files are there
- The release notes are shown correctly
- The `latest` tag points to the new version

### 10. Update the Homebrew formula

The formula is in [presmihaylov/homebrew-taps](https://github.com/presmihaylov/homebrew-taps). In a clone of that repository, run its update script with the version, without a `v`, then commit and push:

```bash
./update_nairid.sh X.X.X
git add Formula/nairid.rb
git commit -m "Update nairid to vX.X.X"
git push
```

### 11. Finish

1. Download and run at least one of the binaries
2. Update the deployments that should use the new version
3. Remove the temporary clone: `rm -rf $TEMP_DIR`

## Release checklist

- [ ] Changes since the last release reviewed
- [ ] Version bumped (patch, minor or major)
- [ ] CHANGELOG.md updated
- [ ] Version bump merged to main and pulled
- [ ] `/tmp/release_notes.md` written for this version
- [ ] `make release` finished without errors
- [ ] GitHub release has all binaries and checksums
- [ ] Tags `X.X.X` and `latest` pushed
- [ ] Homebrew formula updated
- [ ] Pre-roll image ID recorded, and `rollback-pre-X.X.X` on it on every agent host before that host rolls (an existing rollback tag is never moved)
- [ ] After the soak, `rollback-pre-X.X.X` kept and the oldest other `rollback-pre-*` tag removed on every agent host, if there is one

## Troubleshooting

### GitHub CLI is not logged in

```bash
gh auth login
```

### Git push fails over HTTPS

```bash
git remote set-url origin git@github.com:nairiai/nairid.git
```

### Recreate a tag by hand

```bash
git tag -d X.X.X
git push origin :X.X.X

git tag -a X.X.X -m "Release X.X.X"
git push origin X.X.X
```

### Fix the release notes after publishing

```bash
gh release edit X.X.X --notes-file /tmp/release_notes.md
```
