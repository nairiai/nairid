package services

import (
	"context"
	"regexp"
	"strings"

	"nairid/clients"
	"nairid/models"
)

// ToolCall is one finished call of an agent's tool. Input and Output are as the coding tool printed them, so
// they can be JSON.
type ToolCall struct {
	Name   string
	Input  string
	Output string
	Failed bool
}

// OpenedPullRequest is a PR that a tool call seems to have opened. Certain is false when the call may only
// have named the PR, so GitHub has to confirm it.
type OpenedPullRequest struct {
	URL     string
	Certain bool
}

var (
	pullRequestURL = regexp.MustCompile(`https://github\.com/[\w.-]+/[\w.-]+/pull/\d+`)
	escapedSlash   = regexp.MustCompile(`\\+/`)

	shellToolName = regexp.MustCompile(`(?i)^(bash|shell|command_execution)$`)
	// gh as a command of its own: at the start, after a separator, or as what a shell was given to run.
	ghCreate = regexp.MustCompile(
		`(?:^|[\n;&|({` + "`" + `]|\\n|\s-\w*c\s+\\*["'])\s*` +
			`(?:(?:then|do|else|time|env|command|exec|sudo|timeout\s+\S+|\w+=(?:"[^"]*"|'[^']*'|[^\s"'$]*))\s+)*` +
			`(?:[\w./~-]*/)?gh\s(?:[^\n;&|]*?\s)?pr\s+(?:create|new)\b`)
	pullsAddress   = regexp.MustCompile(`repos/[^\s"'/]+/[^\s"'/]+/pulls(?:["'\s\\)]|$)`)
	writesToAPI    = regexp.MustCompile(`(?i)(?:-X|--method|--request)[\s=]*["']?POST|\s(?:-f|-F|-d|--(?:raw-)?field|--input|--data(?:-\w+)?|--json)[\s=]|\.post\(|method["']?\s*[:=]\s*\\*["']POST`)
	readsFromAPI   = regexp.MustCompile(`(?i)(?:-X|--method|--request)[\s=]*["']?GET\b`)
	graphQLCreate  = regexp.MustCompile(`\bcreatePullRequest\s*\(`)
	createToolName = regexp.MustCompile(`(?i)create[_-]?(?:an?[_-]?)?(?:new[_-]?)?(?:draft[_-]?)?pull[_-]?request$`)
	// A tool that runs another tool by name, as Composio's does.
	runsToolByName    = regexp.MustCompile(`(?i)execute|call|run`)
	createToolInInput = regexp.MustCompile(`\bGITHUB_CREATE_(?:AN?_)?PULL_REQUEST\b`)
)

// OpenedPullRequests gives the PRs that call opened: the PR links in the output of a call that opens PRs. A
// link in any other output is a PR the agent only read or mentioned.
func OpenedPullRequests(call ToolCall) []OpenedPullRequest {
	input := escapedSlash.ReplaceAllString(call.Input, "/")
	opens := pullRequestsOpenedAtLeast(call.Name, input)
	if opens == 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, url := range pullRequestURL.FindAllString(input, -1) {
		seen[strings.ToLower(url)] = true
	}
	var opened []OpenedPullRequest
	for _, url := range pullRequestURL.FindAllString(escapedSlash.ReplaceAllString(call.Output, "/"), -1) {
		if key := strings.ToLower(url); !seen[key] {
			seen[key] = true
			opened = append(opened, OpenedPullRequest{URL: url})
		}
	}
	certain := !call.Failed && len(opened) <= opens
	for i := range opened {
		opened[i].Certain = certain
	}
	return opened
}

// pullRequestsOpenedAtLeast counts the places in a call that open a PR. A loop can open more.
func pullRequestsOpenedAtLeast(tool, input string) int {
	if shellToolName.MatchString(tool) {
		opens := len(ghCreate.FindAllString(input, -1)) + len(graphQLCreate.FindAllString(input, -1))
		if writesToAPI.MatchString(input) && !readsFromAPI.MatchString(input) {
			opens += len(pullsAddress.FindAllString(input, -1))
		}
		return opens
	}
	if createToolName.MatchString(tool) {
		return 1
	}
	if runsToolByName.MatchString(tool) {
		return len(createToolInInput.FindAllString(input, -1))
	}
	return 0
}

type toolCallWatchKey struct{}

// WithToolCallWatch gives watch each tool call that an agent started with ctx finishes.
func WithToolCallWatch(ctx context.Context, watch func(ToolCall)) context.Context {
	return context.WithValue(ctx, toolCallWatchKey{}, watch)
}

// OnEachLine reads the lines a coding tool prints: progress for the emitter, and finished tool calls for the
// watch in ctx. It is nil when nobody wants either.
func OnEachLine(
	ctx context.Context,
	emitter ProgressEmitter,
	progressIn func(line []byte) *models.AgentProgressPayload,
	toolCallsIn func(line []byte) []ToolCall,
) clients.ProgressCallback {
	watch, _ := ctx.Value(toolCallWatchKey{}).(func(ToolCall))
	if emitter == nil && watch == nil {
		return nil
	}
	return func(line []byte) {
		if watch != nil {
			for _, call := range toolCallsIn(line) {
				watch(call)
			}
		}
		if emitter == nil {
			return
		}
		if progress := progressIn(line); progress != nil {
			emitter(*progress)
		}
	}
}
