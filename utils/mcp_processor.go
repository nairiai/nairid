package utils

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"nairid/core/log"

	toml "github.com/pelletier/go-toml/v2"
)

// writeFileAsTargetUser writes content to a file, using sudo if necessary.
// When AGENT_EXEC_USER is set and the target path is in that user's home directory,
// the file is written via 'sudo -u <user> tee' to ensure proper ownership and permissions.
// This solves permission issues where nairid (running as 'nairid' user) needs to write
// files to the agent user's home directory (e.g., /home/agentrunner/.claude.json).
func writeFileAsTargetUser(filePath string, content []byte, perm os.FileMode) error {
	execUser := os.Getenv("AGENT_EXEC_USER")
	if execUser == "" {
		// Self-hosted mode: write directly
		return os.WriteFile(filePath, content, perm)
	}

	// Check if the target path is in the agent user's home directory
	agentHome := "/home/" + execUser
	if !strings.HasPrefix(filePath, agentHome) {
		// Not in agent's home, write directly
		return os.WriteFile(filePath, content, perm)
	}

	log.Info("🔌 Writing file as user '%s': %s", execUser, filePath)

	// Use sudo -u <user> tee to write the file with correct ownership
	// The tee command writes stdin to the file, and we redirect stdout to /dev/null
	cmd := exec.Command("sudo", "-u", execUser, "tee", filePath)
	cmd.Stdin = bytes.NewReader(content)
	cmd.Stdout = nil // Discard tee's stdout (it echoes the input)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to write file as user %s: %w (stderr: %s)", execUser, err, stderr.String())
	}

	// Apply file permissions if they differ from the default.
	// tee creates files with umask-based permissions (typically 0664), so we need
	// an explicit chmod to preserve the execute bit from ZIP archives (e.g., skill scripts).
	if perm != 0644 && perm != 0 {
		chmodCmd := exec.Command("sudo", "-u", execUser, "chmod", fmt.Sprintf("%o", perm), filePath)
		var chmodStderr bytes.Buffer
		chmodCmd.Stderr = &chmodStderr
		if err := chmodCmd.Run(); err != nil {
			return fmt.Errorf("failed to chmod file as user %s: %w (stderr: %s)", execUser, err, chmodStderr.String())
		}
	}

	return nil
}

// mkdirAllAsTargetUser creates a directory (and all parent directories), using sudo if necessary.
// When AGENT_EXEC_USER is set and the target path is in that user's home directory,
// the directory is created via 'sudo -u <user> mkdir -p' to ensure proper ownership.
// This solves permission issues where nairid (running as 'nairid' user) needs to create
// directories in the agent user's home directory (e.g., /home/agentrunner/.config/opencode).
// The directory is created with mode 0775 to allow group write access.
func mkdirAllAsTargetUser(dirPath string) error {
	execUser := os.Getenv("AGENT_EXEC_USER")
	if execUser == "" {
		// Self-hosted mode: create directly with 0755
		return os.MkdirAll(dirPath, 0755)
	}

	// Check if the target path is in the agent user's home directory
	agentHome := "/home/" + execUser
	if !strings.HasPrefix(dirPath, agentHome) {
		// Not in agent's home, create directly
		return os.MkdirAll(dirPath, 0755)
	}

	log.Info("📁 Creating directory as user '%s': %s", execUser, dirPath)

	// Use sudo -u <user> mkdir -p to create the directory with correct ownership
	// Use umask 002 to ensure directories are created with 775 permissions (group-writable)
	// This allows both the agent user (owner) and nairid (group member) to write to it
	cmd := exec.Command("sudo", "-u", execUser, "bash", "-c", fmt.Sprintf("umask 002 && mkdir -p '%s'", dirPath))

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to create directory as user %s: %w (stderr: %s)", execUser, err, stderr.String())
	}

	return nil
}

// MCPProcessor defines the interface for processing agent-specific MCP configurations
type MCPProcessor interface {
	// ProcessMCPConfigs processes MCP configs from the eksecd MCP directory
	// and applies them to the agent-specific location.
	// targetHomeDir specifies the home directory to deploy configs to.
	// If empty, uses the current user's home directory.
	ProcessMCPConfigs(targetHomeDir string) error
}

// GetEksecdMCPDir returns the path to the eksecd MCP directory
func GetEksecdMCPDir() (string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}

	return filepath.Join(homeDir, ".config", "eksecd", "mcp"), nil
}

// GetMCPConfigFiles returns a list of JSON files in the eksecd MCP directory
func GetMCPConfigFiles() ([]string, error) {
	mcpDir, err := GetEksecdMCPDir()
	if err != nil {
		return nil, err
	}

	// Check if MCP directory exists
	if _, err := os.Stat(mcpDir); os.IsNotExist(err) {
		log.Info("🔌 MCP directory does not exist: %s", mcpDir)
		return []string{}, nil
	}

	// Read directory
	entries, err := os.ReadDir(mcpDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read MCP directory: %w", err)
	}

	// Filter JSON files
	var mcpFiles []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		if strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			mcpFiles = append(mcpFiles, filepath.Join(mcpDir, entry.Name()))
		}
	}

	return mcpFiles, nil
}

// CleanEksecdMCPDir removes all files from the eksecd MCP directory
// This should be called before downloading new MCP configs from the server to ensure
// stale configs that were deleted on the server are also removed locally.
func CleanEksecdMCPDir() error {
	mcpDir, err := GetEksecdMCPDir()
	if err != nil {
		return err
	}

	// Check if MCP directory exists
	if _, err := os.Stat(mcpDir); os.IsNotExist(err) {
		log.Info("🔌 MCP directory does not exist, nothing to clean: %s", mcpDir)
		return nil
	}

	log.Info("🔌 Cleaning eksecd MCP directory: %s", mcpDir)

	// Remove and recreate the directory to ensure a clean state
	if err := os.RemoveAll(mcpDir); err != nil {
		return fmt.Errorf("failed to remove MCP directory: %w", err)
	}

	// Recreate empty directory
	if err := os.MkdirAll(mcpDir, 0755); err != nil {
		return fmt.Errorf("failed to recreate MCP directory: %w", err)
	}

	log.Info("✅ Successfully cleaned eksecd MCP directory")
	return nil
}

// MergeMCPConfigs reads all MCP JSON files and merges them into a single mcpServers object
// Returns a map[string]interface{} representing the merged MCP server configurations
// Each file is expected to have a top-level "mcpServers" key containing server configurations.
// Duplicate server names across files are handled by adding numeric suffixes (e.g., "server-1", "server-2").
func MergeMCPConfigs() (map[string]interface{}, error) {
	mcpFiles, err := GetMCPConfigFiles()
	if err != nil {
		return nil, fmt.Errorf("failed to get MCP config files: %w", err)
	}

	if len(mcpFiles) == 0 {
		return map[string]interface{}{}, nil
	}

	log.Info("🔌 Merging %d MCP config file(s)", len(mcpFiles))

	mergedServers := make(map[string]interface{})

	for _, mcpFile := range mcpFiles {
		// Read file
		content, err := os.ReadFile(mcpFile)
		if err != nil {
			return nil, fmt.Errorf("failed to read MCP config file %s: %w", mcpFile, err)
		}

		// Parse JSON - expect top-level mcpServers key
		var fileConfig struct {
			MCPServers map[string]interface{} `json:"mcpServers"`
		}
		if err := json.Unmarshal(content, &fileConfig); err != nil {
			return nil, fmt.Errorf("failed to parse MCP config file %s: %w", mcpFile, err)
		}

		// Merge servers from this file into the main map
		for serverName, serverConfig := range fileConfig.MCPServers {
			finalName := uniqueServerName(mergedServers, serverName)

			if finalName != serverName {
				log.Info("🔌 Duplicate server name '%s' detected, using '%s' instead", serverName, finalName)
			}

			mergedServers[finalName] = serverConfig
		}
	}

	return mergedServers, nil
}

// uniqueServerName adds a numeric suffix (e.g. "server-2") when the name is taken.
func uniqueServerName(servers map[string]interface{}, name string) string {
	finalName := name
	for suffix := 2; ; suffix++ {
		if _, exists := servers[finalName]; !exists {
			return finalName
		}
		finalName = fmt.Sprintf("%s-%d", name, suffix)
	}
}

// ClaudeCodeMCPProcessor handles MCP config processing for Claude Code
type ClaudeCodeMCPProcessor struct {
	nairi     *NairiMCP
	stdioOnly bool
}

// NewClaudeCodeMCPProcessor creates a new Claude Code MCP processor. nairi may be nil.
func NewClaudeCodeMCPProcessor(workDir string, nairi *NairiMCP) *ClaudeCodeMCPProcessor {
	return &ClaudeCodeMCPProcessor{nairi: nairi}
}

// ProcessMCPConfigs implements MCPProcessor for Claude Code
// It reads all MCP configs, merges them, and updates ~/.claude.json
// targetHomeDir specifies the home directory to deploy configs to.
// If empty, uses the current user's home directory.
func (p *ClaudeCodeMCPProcessor) ProcessMCPConfigs(targetHomeDir string) error {
	log.Info("🔌 Processing MCP configs for Claude Code agent")

	mcpServers, err := agentMCPServers(p.nairi, p.stdioOnly)
	if err != nil {
		return err
	}

	homeDir, err := resolveHomeDir(targetHomeDir)
	if err != nil {
		return err
	}
	claudeConfigPath := filepath.Join(homeDir, ".claude.json")

	if len(mcpServers) == 0 && !p.stdioOnly {
		log.Info("🔌 No MCP configs found in eksecd MCP directory")
		return clearDeployedJSONMCP(claudeConfigPath, "mcpServers")
	}

	log.Info("🔌 Found %d MCP server(s) to configure", len(mcpServers))
	log.Info("🔌 Deploying MCP configs to home directory: %s", homeDir)

	// Read existing config if it exists
	var existingConfig map[string]interface{}
	if content, err := readFileAsTargetUser(claudeConfigPath); err == nil {
		if err := json.Unmarshal(content, &existingConfig); err != nil {
			log.Info("⚠️  Failed to parse existing .claude.json, creating new config: %v", err)
			existingConfig = make(map[string]interface{})
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to read existing .claude.json: %w", err)
	} else {
		existingConfig = make(map[string]interface{})
	}

	// Update mcpServers key with merged configs
	existingConfig["mcpServers"] = mcpServers

	// Write updated config back
	configJSON, err := json.MarshalIndent(existingConfig, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal .claude.json: %w", err)
	}

	log.Info("🔌 Updating .claude.json at: %s", claudeConfigPath)

	if err := replaceFileAsTargetUser(claudeConfigPath, configJSON, 0644); err != nil {
		return fmt.Errorf("failed to write .claude.json: %w", err)
	}
	if err := recordMCPDeployed(claudeConfigPath); err != nil {
		return fmt.Errorf("failed to record the MCP deployment: %w", err)
	}

	log.Info("✅ Successfully configured %d MCP server(s) for Claude Code", len(mcpServers))
	return nil
}

// OpenCodeMCPProcessor handles MCP config processing for OpenCode
type OpenCodeMCPProcessor struct {
	workDir   string
	nairi     *NairiMCP
	stdioOnly bool
}

// NewOpenCodeMCPProcessor creates a new OpenCode MCP processor. nairi may be nil.
func NewOpenCodeMCPProcessor(workDir string, nairi *NairiMCP) *OpenCodeMCPProcessor {
	return &OpenCodeMCPProcessor{
		workDir: workDir,
		nairi:   nairi,
	}
}

// ProcessMCPConfigs implements MCPProcessor for OpenCode
// It reads all MCP configs, merges them, transforms them to OpenCode format,
// and updates ~/.config/opencode/opencode.json
// targetHomeDir specifies the home directory to deploy configs to.
// If empty, uses the current user's home directory.
func (p *OpenCodeMCPProcessor) ProcessMCPConfigs(targetHomeDir string) error {
	log.Info("🔌 Processing MCP configs for OpenCode agent")

	mcpServers, err := agentMCPServers(p.nairi, p.stdioOnly)
	if err != nil {
		return err
	}

	if len(mcpServers) == 0 && !p.stdioOnly {
		log.Info("🔌 No MCP configs found in eksecd MCP directory")
		homeDir, err := resolveHomeDir(targetHomeDir)
		if err != nil {
			return err
		}
		return clearDeployedJSONMCP(filepath.Join(homeDir, ".config", "opencode", "opencode.json"), "mcp")
	}

	log.Info("🔌 Found %d MCP server(s) to configure", len(mcpServers))

	// Transform Claude Code MCP format to OpenCode format
	opencodeMcpServers := make(map[string]interface{})
	for serverName, serverConfig := range mcpServers {
		configMap, ok := serverConfig.(map[string]interface{})
		if !ok {
			log.Info("⚠️  Skipping invalid MCP server config for %s", serverName)
			continue
		}

		opencodeConfig := make(map[string]interface{})

		// Check if this is a remote server (has "url" field)
		if url, hasURL := configMap["url"]; hasURL {
			opencodeConfig["type"] = "remote"
			opencodeConfig["url"] = url
			if headers, ok := configMap["headers"]; ok {
				opencodeConfig["headers"] = headers
			}
		} else {
			// Local server - transform command + args to command array
			opencodeConfig["type"] = "local"

			var commandArray []string

			// Get the command
			if cmd, ok := configMap["command"].(string); ok {
				commandArray = append(commandArray, cmd)
			}

			// Append args to command array
			if args, ok := configMap["args"].([]interface{}); ok {
				for _, arg := range args {
					if argStr, ok := arg.(string); ok {
						commandArray = append(commandArray, argStr)
					}
				}
			}

			opencodeConfig["command"] = commandArray

			// Transform env -> environment
			if env, ok := configMap["env"]; ok {
				opencodeConfig["environment"] = env
			}
		}

		// Always enable the server
		opencodeConfig["enabled"] = true

		opencodeMcpServers[serverName] = opencodeConfig
	}

	// Without this, one gateway 401 makes OpenCode mark the entry needs_auth for the session.
	nairiEntry, isNairi := opencodeMcpServers[NairiMCPServerName].(map[string]interface{})
	if isNairi && p.nairi != nil {
		nairiEntry["oauth"] = false
	}

	// Determine home directory for OpenCode config
	homeDir := targetHomeDir
	if homeDir == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("failed to get home directory: %w", err)
		}
	}

	log.Info("🔌 Deploying OpenCode MCP configs to home directory: %s", homeDir)

	opencodeConfigDir := filepath.Join(homeDir, ".config", "opencode")
	opencodeConfigPath := filepath.Join(opencodeConfigDir, "opencode.json")

	// Ensure OpenCode config directory exists with correct ownership
	if err := mkdirAllAsTargetUser(opencodeConfigDir); err != nil {
		return fmt.Errorf("failed to create OpenCode config directory: %w", err)
	}

	// Read existing config if it exists
	var existingConfig map[string]interface{}
	if content, err := readFileAsTargetUser(opencodeConfigPath); err == nil {
		if err := json.Unmarshal(content, &existingConfig); err != nil {
			log.Info("⚠️  Failed to parse existing opencode.json, creating new config: %v", err)
			existingConfig = make(map[string]interface{})
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to read existing opencode.json: %w", err)
	} else {
		existingConfig = make(map[string]interface{})
	}

	// Update mcp key with transformed configs
	existingConfig["mcp"] = opencodeMcpServers

	// Write updated config back
	configJSON, err := json.MarshalIndent(existingConfig, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal opencode.json: %w", err)
	}

	log.Info("🔌 Updating opencode.json at: %s", opencodeConfigPath)

	if err := replaceFileAsTargetUser(opencodeConfigPath, configJSON, 0644); err != nil {
		return fmt.Errorf("failed to write opencode.json: %w", err)
	}
	if err := recordMCPDeployed(opencodeConfigPath); err != nil {
		return fmt.Errorf("failed to record the MCP deployment: %w", err)
	}

	log.Info("✅ Successfully configured %d MCP server(s) for OpenCode", len(opencodeMcpServers))
	return nil
}

// codexMCPNetworkEnv names the variables Codex copies from its own env to a stdio MCP server, which
// otherwise gets little more than HOME and PATH: without the proxy a server such as mcp-remote can't
// leave a Daytona sandbox. Only names go in config.toml, so no proxy login is written there.
var codexMCPNetworkEnv = []string{
	"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy",
	"NODE_USE_ENV_PROXY", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "SSL_CERT_DIR", "REQUESTS_CA_BUNDLE",
	"CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "DENO_CERT", "UV_NATIVE_TLS", "UV_SYSTEM_CERTS", "UV_TLS_CA_STORE",
}

// uvTrustEnv together make one choice of the CA store uv trusts.
var uvTrustEnv = map[string]bool{"UV_NATIVE_TLS": true, "UV_SYSTEM_CERTS": true, "UV_TLS_CA_STORE": true}

func setsUVTrust(serverEnv map[string]string) bool {
	for key := range serverEnv {
		if uvTrustEnv[key] {
			return true
		}
	}
	return false
}

// codexMCPEnvVars leaves out every name the server sets itself, in either spelling: Requests and
// Undici prefer an inherited no_proxy over the server's own NO_PROXY. A server that sets any uv
// trust name inherits none of them, since an inherited UV_TLS_CA_STORE outranks its own choice.
func codexMCPEnvVars(serverEnv map[string]string) []string {
	own := make(map[string]bool, len(serverEnv))
	for key := range serverEnv {
		own[strings.ToUpper(key)] = true
	}
	ownUVTrust := setsUVTrust(serverEnv)
	names := make([]string, 0, len(codexMCPNetworkEnv))
	for _, name := range codexMCPNetworkEnv {
		if own[strings.ToUpper(name)] || (ownUVTrust && uvTrustEnv[name]) {
			continue
		}
		names = append(names, name)
	}
	return names
}

// withUVSystemCerts adds UV_SYSTEM_CERTS=true when the uv trust choice, the server's own or else
// nairid's, is only a true UV_NATIVE_TLS: uv 0.14 ignores that name, so a cold uvx install would
// reject the proxy's certificate, whose CA is in the system store.
func withUVSystemCerts(serverEnv map[string]string) {
	lookup := os.Getenv
	if setsUVTrust(serverEnv) {
		lookup = func(name string) string { return serverEnv[name] }
	}
	if nativeTLS, _ := strconv.ParseBool(lookup("UV_NATIVE_TLS")); !nativeTLS {
		return
	}
	if lookup("UV_SYSTEM_CERTS") != "" || lookup("UV_TLS_CA_STORE") != "" {
		return
	}
	serverEnv["UV_SYSTEM_CERTS"] = "true"
}

// codexShellEnvironmentPolicy passes the agent's whole environment to Codex shell commands, as
// Claude Code does: the proxy and CA variables route a shell curl through the secret proxy, and
// vault placeholders (often named *_KEY or *_TOKEN) reach the shell for the proxy to fill.
func codexShellEnvironmentPolicy() map[string]interface{} {
	return map[string]interface{}{
		"inherit":                 "all",
		"ignore_default_excludes": true,
	}
}

// withOptionalMCPStartupGrace sets how long Codex waits for MCP servers before the first turn
// while the gateway is on, and removes nairid's value once it is off. Any other value is the
// customer's and stays.
func withOptionalMCPStartupGrace(config map[string]interface{}, gatewayOn bool) {
	grace, set := config[codexOptionalMCPStartupGraceKey]
	if gatewayOn && !set {
		config[codexOptionalMCPStartupGraceKey] = codexOptionalMCPStartupGraceMs
	}
	if !gatewayOn && set && isNairidStartupGrace(grace) {
		delete(config, codexOptionalMCPStartupGraceKey)
	}
}

// isNairidStartupGrace reports whether a grace equals the one nairid writes. TOML gives int64 or
// float64; nairid's own write is an int until it is read back.
func isNairidStartupGrace(grace interface{}) bool {
	switch n := grace.(type) {
	case int:
		return n == codexOptionalMCPStartupGraceMs
	case int64:
		return n == codexOptionalMCPStartupGraceMs
	case float64:
		return n == codexOptionalMCPStartupGraceMs
	}
	return false
}

// CodexMCPProcessor handles MCP config processing for Codex
type CodexMCPProcessor struct {
	nairi     *NairiMCP
	stdioOnly bool
}

// NewCodexMCPProcessor creates a new Codex MCP processor. nairi may be nil.
func NewCodexMCPProcessor(nairi *NairiMCP) *CodexMCPProcessor {
	return &CodexMCPProcessor{nairi: nairi}
}

// ProcessMCPConfigs merges the MCP configs into ~/.codex/config.toml under targetHomeDir
// (the current user's home if empty) and always sets shell_environment_policy.
func (p *CodexMCPProcessor) ProcessMCPConfigs(targetHomeDir string) error {
	log.Info("🔌 Processing MCP configs for Codex agent")

	mcpServers, err := agentMCPServers(p.nairi, p.stdioOnly)
	if err != nil {
		return err
	}

	// Determine home directory for Codex config
	homeDir := targetHomeDir
	if homeDir == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("failed to get home directory: %w", err)
		}
	}

	log.Info("🔌 Deploying Codex MCP configs to home directory: %s", homeDir)

	codexConfigDir := filepath.Join(homeDir, ".codex")
	codexConfigPath := filepath.Join(codexConfigDir, "config.toml")

	if err := mkdirAllAsTargetUser(codexConfigDir); err != nil {
		return fmt.Errorf("failed to create Codex config directory: %w", err)
	}

	// Read existing config if it exists (read-modify-write)
	existingConfig := make(map[string]interface{})
	if content, err := readFileAsTargetUser(codexConfigPath); err == nil {
		if err := toml.Unmarshal(content, &existingConfig); err != nil {
			log.Info("⚠️  Failed to parse existing config.toml, creating new config: %v", err)
			existingConfig = make(map[string]interface{})
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to read existing config.toml: %w", err)
	}

	existingConfig["shell_environment_policy"] = codexShellEnvironmentPolicy()
	if p.stdioOnly {
		delete(existingConfig, "mcp_servers")
	}

	clearedDeployed := false
	if len(mcpServers) == 0 && mcpWasDeployed(codexConfigPath) {
		delete(existingConfig, "mcp_servers")
		clearedDeployed = true
	}

	gatewayOn := false
	if len(mcpServers) == 0 {
		log.Info("🔌 No MCP configs found, writing config with shell_environment_policy only")
	} else {
		log.Info("🔌 Found %d MCP server(s) to configure", len(mcpServers))

		codexMCPServers := make(map[string]interface{})
		for serverName, serverConfig := range mcpServers {
			configMap, ok := serverConfig.(map[string]interface{})
			if !ok {
				log.Info("⚠️  Skipping invalid MCP server config for %s", serverName)
				continue
			}

			codexServerConfig := make(map[string]interface{})

			// Check if this is a remote server (has "url" field)
			if url, hasURL := configMap["url"]; hasURL {
				codexServerConfig["url"] = url
				if headers, ok := configMap["headers"]; ok {
					codexServerConfig["http_headers"] = headers
				}
			} else {
				// Local server - keep command/args/env format
				strEnv := make(map[string]string)
				env, hasEnv := configMap["env"].(map[string]interface{})
				for k, v := range env {
					strEnv[k] = fmt.Sprintf("%v", v)
				}
				if cmd, ok := configMap["command"].(string); ok {
					codexServerConfig["command"] = cmd
					// Names first: a default added below must not stop nairid's UV_NATIVE_TLS reaching an older uv.
					codexServerConfig["env_vars"] = codexMCPEnvVars(strEnv)
					withUVSystemCerts(strEnv)
				}
				if hasEnv || len(strEnv) > 0 {
					codexServerConfig["env"] = strEnv
				}

				if args, ok := configMap["args"].([]interface{}); ok {
					strArgs := make([]string, 0, len(args))
					for _, arg := range args {
						if argStr, ok := arg.(string); ok {
							strArgs = append(strArgs, argStr)
						}
					}
					codexServerConfig["args"] = strArgs
				}
			}

			codexServerConfig["enabled"] = true
			codexMCPServers[serverName] = codexServerConfig
		}

		// With the gateway on, a customer server named "nairi" was renamed, so this is our entry.
		nairiEntry, isNairi := codexMCPServers[NairiMCPServerName].(map[string]interface{})
		if isNairi && p.nairi != nil {
			nairiEntry["startup_timeout_sec"] = codexNairiStartupTimeoutSec
			gatewayOn = true
		}

		existingConfig["mcp_servers"] = codexMCPServers
	}
	withOptionalMCPStartupGrace(existingConfig, gatewayOn)

	configTOML, err := toml.Marshal(existingConfig)
	if err != nil {
		return fmt.Errorf("failed to marshal config.toml: %w", err)
	}

	log.Info("🔌 Updating config.toml at: %s", codexConfigPath)

	if err := replaceFileAsTargetUser(codexConfigPath, configTOML, 0644); err != nil {
		return fmt.Errorf("failed to write config.toml: %w", err)
	}
	if clearedDeployed {
		if err := forgetMCPDeployed(codexConfigPath); err != nil {
			return fmt.Errorf("failed to record the MCP deployment: %w", err)
		}
	}
	if len(mcpServers) > 0 {
		if err := recordMCPDeployed(codexConfigPath); err != nil {
			return fmt.Errorf("failed to record the MCP deployment: %w", err)
		}
	}

	log.Info("✅ Successfully configured %d MCP server(s) for Codex", len(mcpServers))
	return nil
}

// NewStdioOnlyMCPProcessor creates a processor for agentType that writes only the stdio servers of
// the downloaded configs, plus the gateway entry when nairi is set, replacing the MCP servers an
// earlier run wrote. Managed agents use it.
func NewStdioOnlyMCPProcessor(agentType string, nairi *NairiMCP) (MCPProcessor, error) {
	switch agentType {
	case "claude":
		return &ClaudeCodeMCPProcessor{nairi: nairi, stdioOnly: true}, nil
	case "opencode":
		return &OpenCodeMCPProcessor{nairi: nairi, stdioOnly: true}, nil
	case "codex":
		return &CodexMCPProcessor{nairi: nairi, stdioOnly: true}, nil
	case "cursor":
		return NewNoOpMCPProcessor(), nil
	}
	return nil, fmt.Errorf("unknown agent type: %s", agentType)
}

// NoOpMCPProcessor is a no-op implementation for agents that don't support MCP configs
type NoOpMCPProcessor struct{}

// NewNoOpMCPProcessor creates a new no-op MCP processor
func NewNoOpMCPProcessor() *NoOpMCPProcessor {
	return &NoOpMCPProcessor{}
}

// ProcessMCPConfigs implements MCPProcessor with no operation
func (p *NoOpMCPProcessor) ProcessMCPConfigs(targetHomeDir string) error {
	log.Info("🔌 MCP config processing not supported for this agent type")
	return nil
}
