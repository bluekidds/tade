package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// AgentDef describes how to drive one AI CLI, interactively and headless.
type AgentDef struct {
	Cmd        []string `json:"cmd"`                   // interactive argv
	Headless   []string `json:"headless"`              // headless argv, {prompt} is replaced
	ModelFlag  string   `json:"model_flag,omitempty"`  // e.g. --model
	JSON       []string `json:"json,omitempty"`        // flags for machine-readable output
	Yolo       []string `json:"yolo,omitempty"`        // flags for auto-approve
	SystemFlag string   `json:"system_flag,omitempty"` // flag to append a system prompt (interactive)
	Waiting    []string `json:"waiting,omitempty"`     // extra regexps meaning "needs human input"
	Working    []string `json:"working,omitempty"`     // extra regexps meaning "busy"
}

// Role maps a job (planner/dev/ops) to an agent + model.
type Role struct {
	Agent string `json:"agent"`
	Model string `json:"model"`
	Yolo  bool   `json:"yolo,omitempty"`
	Desc  string `json:"desc,omitempty"`
}

type Config struct {
	Agents       map[string]AgentDef `json:"agents"`
	Roles        map[string]Role     `json:"roles"`
	SidebarWidth int                 `json:"sidebar_width"`
	Prefix       string              `json:"focus_key"` // tmux key (no prefix) that jumps back to the sidebar
	// ContextWindows maps a model name (substring match) to its context window in tokens, e.g.
	// {"claude-opus-5-5": 300000}. Unknown claude models use 200000, "[1m]" models 1000000.
	ContextWindows map[string]int `json:"context_windows,omitempty"`
	// Prices maps a model name (substring match) to $/Mtok prices, used to cost a claude session
	// from its transcript. {"claude-foo": {"input":5,"output":25,"cache_write":6.25,"cache_read":0.5}}
	Prices map[string]Price `json:"prices,omitempty"`
}

func defaultConfig() Config {
	return Config{
		Agents: map[string]AgentDef{
			"claude": {
				Cmd: []string{"claude"}, Headless: []string{"claude", "-p", "{prompt}"},
				ModelFlag: "--model", JSON: []string{"--output-format", "json"},
				Yolo: []string{"--dangerously-skip-permissions"}, SystemFlag: "--append-system-prompt",
				Working: []string{`esc to interrupt`},
			},
			"codex": {
				Cmd: []string{"codex"}, Headless: []string{"codex", "exec", "{prompt}"},
				ModelFlag: "-m", JSON: []string{"--json"},
				Yolo:    []string{"--dangerously-bypass-approvals-and-sandbox"},
				Working: []string{`esc to interrupt`, `Working`},
			},
			"grok": {
				Cmd: []string{"grok"}, Headless: []string{"grok", "-p", "{prompt}", "--no-auto-update"},
				ModelFlag: "-m", JSON: []string{"--output-format", "json"}, Yolo: []string{"--always-approve"},
			},
			"agy": { // Google Antigravity CLI
				Cmd: []string{"agy"}, Headless: []string{"agy", "-p", "{prompt}"},
				ModelFlag: "--model", JSON: []string{"--output-format", "json"},
				Yolo: []string{"--dangerously-skip-permissions"},
			},
			"muse": { // Meta Muse Code
				Cmd: []string{"muse"}, Headless: []string{"muse", "exec", "{prompt}"},
				JSON: []string{"--json"}, Yolo: []string{"--yolo"},
			},
			// AC31: more agent CLIs. Only flags that are documented by each CLI are set.
			"gemini": { // Google Gemini CLI (runs under node)
				Cmd: []string{"gemini"}, Headless: []string{"gemini", "-p", "{prompt}"},
				ModelFlag: "-m", JSON: []string{"--output-format", "json"}, Yolo: []string{"--yolo"},
			},
			"opencode": {
				Cmd: []string{"opencode"}, Headless: []string{"opencode", "run", "{prompt}"}, ModelFlag: "-m",
			},
			"copilot": { // GitHub Copilot CLI (runs under node)
				Cmd: []string{"copilot"}, Headless: []string{"copilot", "-p", "{prompt}"},
				Yolo: []string{"--allow-all-tools"},
			},
			"cursor": { // Cursor Agent CLI (binary: cursor-agent)
				Cmd: []string{"cursor-agent"}, Headless: []string{"cursor-agent", "-p", "{prompt}"},
			},
			"kimi":  {Cmd: []string{"kimi"}},
			"crush": {Cmd: []string{"crush"}},
		},
		Roles: map[string]Role{
			"planner": {Agent: "claude", Model: "opus", Desc: "high-level planning and specs"},
			"dev":     {Agent: "claude", Model: "sonnet", Desc: "main implementation"},
			"ops":     {Agent: "claude", Model: "haiku", Yolo: true, Desc: "files, shell, git"},
		},
		SidebarWidth:   34,
		Prefix:         "M-s",
		ContextWindows: defaultContextWindows(),
		Prices:         defaultPrices(),
	}
}

// homeDir is where tade keeps all of its state (config, ctxcache.json, session.json, bus, logs, hosts, vault):
// $TADE_HOME, default ~/.tade. TADE_SOCKET only isolates the tmux server; set TADE_HOME too for a sandbox.
func homeDir() string {
	if h := os.Getenv("TADE_HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".tade")
}

func configPath() string { return filepath.Join(homeDir(), "config.json") }

// loadConfig reads ~/.tade/config.json, merging it over the defaults.
// loadConfig never writes anything: a missing file just means the defaults.
func loadConfig() Config {
	c := defaultConfig()
	b, err := os.ReadFile(configPath())
	if err != nil {
		// A missing (or unreadable) config is never written: the defaults live in memory. Users who want to
		// customise create ~/.tade/config.json themselves (`tade config` prints the path).
		return c
	}
	var u Config
	if err := json.Unmarshal(b, &u); err != nil {
		fmt.Fprintln(os.Stderr, "tade: bad config, using defaults:", err)
		return c
	}
	for k, v := range u.Agents {
		c.Agents[k] = v
	}
	for k, v := range u.Roles {
		c.Roles[k] = v
	}
	if u.SidebarWidth > 0 {
		c.SidebarWidth = u.SidebarWidth
	}
	if u.Prefix != "" {
		c.Prefix = u.Prefix
	}
	for k, v := range u.ContextWindows {
		c.ContextWindows[k] = v
	}
	ctxWindowTable = c.ContextWindows
	for k, v := range u.Prices {
		c.Prices[k] = v
	}
	priceTable = c.Prices
	return c
}

// Resolve turns "dev", "claude" or "claude:opus" into agent kind + model + role.
func (c Config) Resolve(target, model string) (kind, mdl, role string, yolo bool, err error) {
	if r, ok := c.Roles[target]; ok {
		kind, mdl, role, yolo = r.Agent, r.Model, target, r.Yolo
	} else {
		kind = target
		if i := strings.IndexByte(target, ':'); i > 0 {
			kind, mdl = target[:i], target[i+1:]
		}
	}
	if model != "" {
		mdl = model
	}
	if _, ok := c.Agents[kind]; !ok {
		return "", "", "", false, fmt.Errorf("unknown agent or role %q (agents: %s; roles: %s)", target, keys(c.Agents), keys(c.Roles))
	}
	return
}

// HeadlessArgv builds the one-shot command line for an agent.
func (c Config) HeadlessArgv(kind, prompt, model string, jsonOut, yolo bool) []string {
	d := c.Agents[kind]
	var argv []string
	for _, a := range d.Headless {
		argv = append(argv, strings.ReplaceAll(a, "{prompt}", prompt))
	}
	if model != "" && d.ModelFlag != "" {
		argv = append(argv, d.ModelFlag, model)
	}
	if jsonOut {
		argv = append(argv, d.JSON...)
	}
	if yolo {
		argv = append(argv, d.Yolo...)
	}
	return argv
}

// InteractiveArgv builds the argv for a long-lived TUI agent.
func (c Config) InteractiveArgv(kind, model, system string, yolo bool) []string {
	d := c.Agents[kind]
	argv := append([]string{}, d.Cmd...)
	if model != "" && d.ModelFlag != "" {
		argv = append(argv, d.ModelFlag, model)
	}
	if yolo {
		argv = append(argv, d.Yolo...)
	}
	if system != "" && d.SystemFlag != "" {
		argv = append(argv, d.SystemFlag, system)
	}
	return argv
}

func keys[V any](m map[string]V) string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sortStrings(ks)
	return strings.Join(ks, ",")
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

var nameRe = lazyRe(`[^A-Za-z0-9_.-]+`)

func cleanName(s string) string {
	s = nameRe().ReplaceAllString(s, "-")
	return strings.Trim(s, "-.")
}

func peerProtocol(name string) string {
	return fmt.Sprintf("You are agent %q inside tade, a multi-agent workspace. Other AI agents (claude, codex, grok, agy, muse) run beside you. "+
		"Shell commands available: `tade agents` lists peers and their status; `tade send <peer> \"msg\"` messages a peer; "+
		"`tade ask <peer|role> \"question\"` asks and waits for the answer (roles: planner=opus, dev=sonnet, ops=haiku); "+
		"`tade inbox` shows messages to you. Messages to you arrive as lines starting with \"[tade from X]\"; answer with `tade send X \"...\"`.", name)
}
