package services

import (
	"slices"
	"testing"
)

func TestOpenedPullRequests(t *testing.T) {
	const (
		pr    = "https://github.com/acme/api/pull/41"
		other = "https://github.com/acme/web/pull/7"
	)
	sure := []OpenedPullRequest{{URL: pr, Certain: true}}
	unsure := []OpenedPullRequest{{URL: pr}}
	bash := func(command string) ToolCall { return ToolCall{Name: "Bash", Input: command, Output: pr + "\n"} }
	cases := []struct {
		name string
		call ToolCall
		want []OpenedPullRequest
	}{
		{"gh pr create", bash(`gh pr create --title "Fix" --body "x"`), sure},
		{"after another command", bash("git push -u origin HEAD && gh pr create --fill"), sure},
		{"on its own line", bash("cd ../web\ngh pr create --fill"), sure},
		{"in a variable", bash(`URL=$(gh pr create --fill); echo "$URL"`), unsure},
		{"with a token and a path", bash(`GH_TOKEN="$T" /usr/bin/gh -R acme/api pr create --fill`), sure},
		{"gh pr new", bash("gh pr new --fill"), sure},
		{"through codex's shell", ToolCall{Name: "command_execution", Input: `/bin/bash -lc "gh pr create --fill"`, Output: pr}, sure},
		{"gh api", bash("gh api repos/acme/api/pulls -f title=Fix -f head=fix -f base=main"), sure},
		{"curl", ToolCall{
			Name: "bash", Input: `curl -X POST https://api.github.com/repos/acme/api/pulls -d @pr.json`,
			Output: `{"html_url":"` + pr + `","_links":{"html":{"href":"` + pr + `"}}}`,
		}, sure},
		{"GraphQL", bash(`gh api graphql -f query='mutation { createPullRequest(input: {}) { pullRequest { url } } }'`), sure},
		{"GitHub's MCP tool", ToolCall{
			Name: "mcp__github__create_pull_request", Input: `{"title":"Fix"}`, Output: `[{"text":"{\"url\":\"https:\/\/github.com\/acme\/api\/pull\/41\"}"}]`,
		}, sure},
		{"Composio's tool", ToolCall{
			Name: "mcp__composio__COMPOSIO_MULTI_EXECUTE_TOOL", Input: `{"tool_slug":"GITHUB_CREATE_A_PULL_REQUEST"}`, Output: pr,
		}, sure},
		{"two in one call", ToolCall{Name: "Bash", Input: "gh pr create --fill; cd ../web; gh pr create --fill", Output: pr + "\n" + other},
			[]OpenedPullRequest{{URL: pr, Certain: true}, {URL: other, Certain: true}}},
		{"more links than creates", ToolCall{Name: "Bash", Input: "gh pr create --fill; gh pr list", Output: pr + "\n" + other},
			nil},
		{"a create next to a list of others", ToolCall{
			Name: "Bash", Input: "gh pr create --fill && gh pr list --json url", Output: pr + "\n" + `[{"url":"` + other + `"},{"url":"` + pr + `"}]`,
		}, unsure},
		{"a create next to a list of bare links", bash("gh pr create --fill; gh pr list --json url -q '.[].url'"), nil},
		{"a loop of creates", ToolCall{Name: "Bash", Input: "for r in a b; do gh pr create --fill -R acme/$r; done", Output: pr + "\n" + other},
			[]OpenedPullRequest{{URL: pr}, {URL: other}}},
		{"curl with a short data flag", bash("curl -sSfd @pr.json https://api.github.com/repos/acme/api/pulls"), sure},
		{"a script with the address in a variable",
			bash("python3 - <<'E'\nurl = 'https://api.github.com/repos/acme/api/pulls'\nprint(requests.post(url, json=pr).json()['html_url'])\nE"), unsure},
		{"a failed create", ToolCall{Name: "Bash", Input: "gh pr create --fill", Output: "network error, see " + pr, Failed: true}, unsure},
		{"a PR that the branch has already", ToolCall{
			Name: "Bash", Input: "gh pr create --fill", Output: "\"a pull request for branch \\\"x\\\" already exists:\\n" + pr + "\"", Failed: true,
		}, nil},
		{"a create that may be skipped", bash("gh pr view 41 --json url -q .url || gh pr create --fill"), nil},
		{"a create that may be skipped, with nothing else to print", bash("test -f done || gh pr create --fill"), unsure},
		{"a create and then its view", bash("gh pr create --fill && gh pr view --json url -q .url"), unsure},
		{"a create before a list", bash("gh pr create --fill && gh pr list --json url"), unsure},
		{"a dropped read and a write through the API", ToolCall{
			Name:   "Bash",
			Input:  "gh api -X GET repos/acme/api >/dev/null && gh api -X POST repos/acme/api/pulls --input pr.json",
			Output: `{"html_url":"` + pr + `","number":41}`,
		}, sure},
		{"a read with only its errors dropped", ToolCall{
			Name: "Bash", Input: "gh api repos/acme/api/pulls 2>/dev/null; gh pr create --fill", Output: `[{"html_url":"` + other + `"}]` + "\n" + pr,
		}, unsure},
		{"curl on several lines", bash("curl -X POST \\\n  https://api.github.com/repos/acme/api/pulls \\\n  -d @pr.json"), sure},
		{"a link from the command", ToolCall{Name: "Bash", Input: `gh pr create --body "After ` + other + `"`, Output: other + "\n" + pr}, sure},

		{"view", bash("gh pr view 41"), nil},
		{"list", bash("gh pr list --json url"), nil},
		{"edit and comment", bash("gh pr edit 41 --title x && gh pr comment 41 --body y"), nil},
		{"reading through the API", bash("gh api repos/acme/api/pulls"), nil},
		{"reading through the API with fields", bash("gh api --method GET repos/acme/api/pulls -f state=open"), nil},
		{"curl that fails on errors", bash("curl -f https://api.github.com/repos/acme/api/pulls"), nil},
		{"curl through a proxy", bash("curl -x post.example.com https://api.github.com/repos/acme/api/pulls"), nil},
		{"curl with fields in the address", bash("curl -G https://api.github.com/repos/acme/api/pulls -d state=open"), nil},
		{"curl with grouped flags", bash("curl -GsS https://api.github.com/repos/acme/api/pulls -d state=open"), nil},
		{"curl into cut", bash("curl -s https://api.github.com/repos/acme/api/pulls | cut -d , -f 1"), nil},
		{"commenting through the API", bash("gh api repos/acme/api/pulls/41/comments -f body=x"), nil},
		{"only named in a text", bash(`grep -rn "gh pr create" docs`), nil},
		{"another tool", ToolCall{Name: "Read", Input: `{"file":"gh pr create"}`, Output: pr}, nil},
		{"updating with an MCP tool", ToolCall{Name: "mcp__github__update_pull_request", Input: "{}", Output: pr}, nil},
		{"reviewing with an MCP tool", ToolCall{Name: "mcp__github__create_pull_request_review", Input: "{}", Output: pr}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := OpenedPullRequests(c.call); !slices.Equal(got, c.want) {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}
