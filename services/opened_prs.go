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
// have shown the PR, so GitHub has to confirm who made it.
type OpenedPullRequest struct {
	URL     string
	Certain bool
}

var (
	pullRequestURL = regexp.MustCompile(`https://github\.com/[\w.-]+/[\w.-]+/pull/\d+`)
	// gh pr create names the PR that a branch already has.
	existingPullRequest = regexp.MustCompile(`(?i)already exists\W{0,20}(?:\\*n)?\s*(` + pullRequestURL.String() + `)`)
	escapedSlash        = regexp.MustCompile(`\\+/`)

	shellToolName = regexp.MustCompile(`(?i)^(bash|shell|command_execution)$`)
	// gh as a command of its own: at the start, after a separator, or as what a shell was given to run.
	ghCreate = regexp.MustCompile(
		`(?:^|[\n;&|({` + "`" + `]|\\n|\s-\w*c\s+\\*["'])\s*` +
			`(?:(?:then|do|else|time|env|command|exec|sudo|timeout\s+\S+|\w+=(?:"[^"]*"|'[^']*'|[^\s"'$]*))\s+)*` +
			`(?:[\w./~-]*/)?gh\s(?:[^\n;&|]*?\s)?pr\s+(?:create|new)\b`)
	commandEnd = regexp.MustCompile(`\n|;|&&|\|`)
	// Shell that may skip the create, hide its failure, or show another PR.
	mayShowAnother = regexp.MustCompile(`\||\b(?:if|case|while|until|cat|echo|printf)\b|\bpr\s+(?:view|list|status|checks|edit|merge|ready|close|reopen|comment|review)\b|\bgh\s+search\b`)
	callsAPI       = regexp.MustCompile(`\bgh\s+api\b|\bcurl\b`)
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
	output := escapedSlash.ReplaceAllString(call.Output, "/")
	opens, sure := pullRequestsOpenedBy(call.Name, input)
	if opens == 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, url := range pullRequestURL.FindAllString(input, -1) {
		seen[strings.ToLower(url)] = true
	}
	for _, existing := range existingPullRequest.FindAllStringSubmatch(output, -1) {
		seen[strings.ToLower(existing[1])] = true
	}
	var opened []OpenedPullRequest
	for _, url := range pullRequestURL.FindAllString(output, -1) {
		if key := strings.ToLower(url); !seen[key] {
			seen[key] = true
			opened = append(opened, OpenedPullRequest{URL: url})
		}
	}
	certain := sure && !call.Failed && len(opened) <= opens
	for i := range opened {
		opened[i].Certain = certain
	}
	return opened
}

// pullRequestsOpenedBy counts the places in a call that open a PR; a loop can open more. sure is false when the
// call can succeed without opening one, or can show others.
func pullRequestsOpenedBy(tool, input string) (opens int, sure bool) {
	if shellToolName.MatchString(tool) {
		throughAPI := pullRequestsOpenedThroughAPI(input)
		opens = len(ghCreate.FindAllString(input, -1)) + throughAPI
		return opens, !mayShowAnother.MatchString(input) && len(callsAPI.FindAllString(input, -1)) <= throughAPI
	}
	if createToolName.MatchString(tool) {
		return 1, true
	}
	if runsToolByName.MatchString(tool) {
		return len(createToolInInput.FindAllString(input, -1)), true
	}
	return 0, false
}

func pullRequestsOpenedThroughAPI(input string) int {
	opens := len(graphQLCreate.FindAllString(input, -1))
	writes := func(command string) bool {
		return pullsAddress.MatchString(command) && writesToAPI.MatchString(command) && !readsFromAPI.MatchString(command)
	}
	perCommand := 0
	for _, command := range commandEnd.Split(strings.ReplaceAll(input, "\\\n", " "), -1) {
		if writes(command) {
			perCommand++
		}
	}
	// A script can name the address on one line and write to it on another.
	if perCommand == 0 && writes(input) {
		perCommand = 1
	}
	return opens + perCommand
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
