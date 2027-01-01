package clients

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"nairid/core/log"
)

// SlackMCPAuthVariable carries the key of the turn's Slack MCP server, so it is in no command line or log.
// Codex drops names with KEY, SECRET or TOKEN from its shell.
const SlackMCPAuthVariable = "NAIRI_SLACK_MCP_KEY"

const openCodeConfigVariable = "OPENCODE_CONFIG_CONTENT"

// SlackMCP is the MCP server a turn talks to people in Slack with. It is given to one run of the coding tool and
// never written to its config: its headers name the turn.
type SlackMCP struct {
	Name          string
	URL           string
	Authorization string
	Headers       map[string]string
}

type slackMCPKey struct{}

// WithSlackMCP gives the server to the coding tool started with ctx.
func WithSlackMCP(ctx context.Context, server *SlackMCP) context.Context {
	return context.WithValue(ctx, slackMCPKey{}, server)
}

// SlackMCPFrom is the server WithSlackMCP gave, or nil.
func SlackMCPFrom(ctx context.Context) *SlackMCP {
	server, _ := ctx.Value(slackMCPKey{}).(*SlackMCP)
	return server
}

// HasSlackMCP reports whether the coding tool started with ctx can answer in Slack itself.
func HasSlackMCP(ctx context.Context) bool { return SlackMCPFrom(ctx) != nil }

func (s *SlackMCP) headersWith(authorization string) map[string]string {
	headers := maps.Clone(s.Headers)
	headers["Authorization"] = authorization
	return headers
}

// ClaudeSlackMCPArgs adds the turn's Slack server to the ones in Claude Code's config.
func ClaudeSlackMCPArgs(ctx context.Context) []string {
	server := SlackMCPFrom(ctx)
	if server == nil {
		return nil
	}
	config, err := json.Marshal(map[string]any{"mcpServers": map[string]any{server.Name: map[string]any{
		"type": "http", "url": server.URL, "headers": server.headersWith("${" + SlackMCPAuthVariable + "}"),
		// Claude Code otherwise hides the tools of agents with many servers behind a search.
		"alwaysLoad": true,
	}}})
	if err != nil {
		log.Warn("⚠️ Failed to write the Slack MCP config for Claude Code: %v", err)
		return nil
	}
	return []string{"--mcp-config", string(config)}
}

// ClaudeSlackMCPAllowRule lets Claude Code call the tools outside bypass mode, where nobody answers a prompt.
func ClaudeSlackMCPAllowRule(ctx context.Context) []string {
	if server := SlackMCPFrom(ctx); server != nil {
		return []string{"mcp__" + server.Name}
	}
	return nil
}

// CodexSlackMCPArgs adds the turn's Slack server to the ones in Codex's config.
func CodexSlackMCPArgs(ctx context.Context) []string {
	server := SlackMCPFrom(ctx)
	if server == nil {
		return nil
	}
	headers := make([]string, 0, len(server.Headers))
	for _, name := range slices.Sorted(maps.Keys(server.Headers)) {
		headers = append(headers, strconv.Quote(name)+"="+strconv.Quote(server.Headers[name]))
	}
	prefix := "mcp_servers." + server.Name + "."
	return []string{
		"-c", prefix + "url=" + strconv.Quote(server.URL),
		"-c", prefix + "http_headers={" + strings.Join(headers, ",") + "}",
		"-c", prefix + `env_http_headers={"Authorization"=` + strconv.Quote(SlackMCPAuthVariable) + "}",
		"-c", prefix + "enabled=true",
		// Codex in exec mode refuses a tool call that would ask somebody.
		"-c", prefix + `default_tools_approval_mode="approve"`,
	}
}

// withSlackMCP gives the coding tool the key of the turn's Slack server, and OpenCode the server itself: it takes
// more config only from its environment.
func withSlackMCP(ctx context.Context, name string, env []string) []string {
	server := SlackMCPFrom(ctx)
	if server == nil {
		return env
	}
	env = append(slices.Clone(env), SlackMCPAuthVariable+"="+server.Authorization)
	if name != "opencode" {
		return env
	}
	config := map[string]any{}
	env = slices.DeleteFunc(env, func(entry string) bool {
		value, found := strings.CutPrefix(entry, openCodeConfigVariable+"=")
		if found {
			if err := json.Unmarshal([]byte(value), &config); err != nil {
				log.Warn("⚠️ %s is not JSON, so it is left out of this turn: %v", openCodeConfigVariable, err)
				config = map[string]any{}
			}
		}
		return found
	})
	servers, _ := config["mcp"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	servers[server.Name] = map[string]any{
		"type": "remote", "url": server.URL, "enabled": true, "oauth": false,
		"headers": server.headersWith("{env:" + SlackMCPAuthVariable + "}"),
	}
	config["mcp"] = servers
	encoded, err := json.Marshal(config)
	if err != nil {
		log.Warn("⚠️ Failed to write the Slack MCP config for OpenCode: %v", err)
		return env
	}
	return append(env, openCodeConfigVariable+"="+string(encoded))
}
