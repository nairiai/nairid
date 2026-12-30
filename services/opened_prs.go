package services

import (
	"context"
	"regexp"
	"slices"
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
	// Shell that may skip the create or hide its failure.
	maySkip = regexp.MustCompile(`\||\b(?:if|case|while|until|echo|printf)\b`)
	// Commands that can print links of PRs made elsewhere, also by another job with the same login.
	printsOthers   = regexp.MustCompile(`\bcat\b|\bpr\s+(?:view|checks|edit|merge|ready|close|reopen|comment|review|list|status)\b|\bgh\s+search\b`)
	picksFields    = regexp.MustCompile(`\s-q\b|--template\b|\bjq\b`)
	discardsOutput = regexp.MustCompile(`(?:^|[^\d>&]|&|\b1)>\s*/dev/null`)
	linkOnALine    = regexp.MustCompile(`(?m)^\s*["']?(` + pullRequestURL.String() + `)["']?\s*$`)

	ghAPI        = regexp.MustCompile(`\bgh\s+api\b`)
	curl         = regexp.MustCompile(`\bcurl\b`)
	pullsAddress = regexp.MustCompile(`repos/[^\s"'/]+/[^\s"'/]+/pulls(?:["'\s\\)]|$)`)
	// curl reads -x as a proxy and -f as "fail", so these flags keep their case.
	requestMethod  = regexp.MustCompile(`(?:\s-[a-zA-Z]*X|--method|--request)[\s=]*\\*["']?([a-zA-Z]+)`)
	ghFields       = regexp.MustCompile(`\s(?:-[fF]|--(?:raw-)?field|--input)[\s=]`)
	curlData       = regexp.MustCompile(`\s(?:-[a-zA-Z]*[dF][\s=@"'\\]|--(?:data(?:-\w+)?|json|form(?:-string)?)[\s=])`)
	curlGet        = regexp.MustCompile(`\s(?:-[a-zA-Z]*[GI][a-zA-Z]*|--get|--head)\b`)
	scriptPost     = regexp.MustCompile(`(?i)\.post\(|method["']?\s*[:=]\s*\\*["']POST`)
	scriptGet      = regexp.MustCompile(`(?i)\.get\(`)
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
	if shellToolName.MatchString(call.Name) {
		opened = withoutOthers(opened, call.Failed, input, output, opens)
	}
	certain := sure && !call.Failed && len(opened) <= opens
	for i := range opened {
		opened[i].Certain = certain
	}
	return opened
}

// withoutOthers keeps the links that a create printed when the same call also ran commands that print links: a
// create prints its link on a line of its own. It keeps none when these cannot be told apart.
func withoutOthers(opened []OpenedPullRequest, failed bool, input, output string, opens int) []OpenedPullRequest {
	if !showsOthers(input) {
		return opened
	}
	// With only && between the commands, every create worked and printed its link.
	everyCreatePrinted := !failed && !maySkip.MatchString(input) && !strings.ContainsAny(input, ";\n")
	if picksFields.MatchString(input) && !everyCreatePrinted {
		return nil
	}
	onALine := map[string]bool{}
	for _, line := range linkOnALine.FindAllStringSubmatch(strings.ReplaceAll(output, `\n`, "\n"), -1) {
		onALine[strings.ToLower(line[1])] = true
	}
	opened = slices.DeleteFunc(opened, func(pullRequest OpenedPullRequest) bool {
		return !onALine[strings.ToLower(pullRequest.URL)]
	})
	if len(opened) > opens {
		return nil
	}
	return opened
}

// pullRequestsOpenedBy counts the places in a call that open a PR; a loop can open more. sure is false when the
// call can succeed without opening one, or can show others.
func pullRequestsOpenedBy(tool, input string) (opens int, sure bool) {
	if shellToolName.MatchString(tool) {
		throughAPI := pullRequestsOpenedThroughAPI(input)
		opens = len(ghCreate.FindAllString(input, -1)) + throughAPI
		if opens == 0 && scriptMayOpenOne(input) {
			return 1, false
		}
		return opens, !maySkip.MatchString(input) && !showsOthers(input)
	}
	if createToolName.MatchString(tool) {
		return 1, true
	}
	if runsToolByName.MatchString(tool) {
		return len(createToolInInput.FindAllString(input, -1)), true
	}
	return 0, false
}

// showsOthers says whether a command in input, other than one that opens a PR, may print links of PRs.
func showsOthers(input string) bool {
	return slices.ContainsFunc(commandsIn(input), func(command string) bool {
		if discardsOutput.MatchString(command) {
			return false
		}
		return printsOthers.MatchString(command) || apiCallsIn(command) > pullRequestsOpenedThroughAPI(command)
	})
}

func apiCallsIn(input string) int {
	return len(ghAPI.FindAllString(input, -1)) + len(curl.FindAllString(input, -1))
}

func commandsIn(input string) []string {
	return commandEnd.Split(strings.ReplaceAll(input, "\\\n", " "), -1)
}

func pullRequestsOpenedThroughAPI(input string) int {
	opens := len(graphQLCreate.FindAllString(input, -1))
	for _, command := range commandsIn(input) {
		if pullsAddress.MatchString(command) && postsToAPI(command) {
			opens++
		}
	}
	return opens
}

func postsToAPI(command string) bool {
	if method := requestMethod.FindStringSubmatch(command); method != nil {
		return strings.EqualFold(method[1], "POST")
	}
	if ghAPI.MatchString(command) {
		return ghFields.MatchString(command)
	}
	if curl.MatchString(command) {
		return curlData.MatchString(command) && !curlGet.MatchString(command)
	}
	return scriptPost.MatchString(command)
}

// scriptMayOpenOne is for a script that names the address on one line and posts to it on another.
func scriptMayOpenOne(input string) bool {
	readsThere := slices.ContainsFunc(commandsIn(input), func(command string) bool {
		return pullsAddress.MatchString(command) && apiCallsIn(command) > 0
	})
	method := requestMethod.FindStringSubmatch(input)
	posts := scriptPost.MatchString(input) || method != nil && strings.EqualFold(method[1], "POST")
	return pullsAddress.MatchString(input) && posts && !readsThere && !scriptGet.MatchString(input)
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
