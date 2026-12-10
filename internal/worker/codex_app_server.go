package worker

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhoushoujianwork/offload/internal/text"
)

const codexAppServerProtocol = "codex-app-server"

const codexAppServerMaxFrame = 32 << 20

type jsonRPCMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

type appServerParser struct {
	mu               sync.Mutex
	w                io.WriteCloser
	nextID           int
	turnStartRequest string
	pending          map[string]chan jsonRPCMessage
	done             chan struct{}
	doneOnce         sync.Once
	err              error
	s                streamSummary
	threadID         string
	turnID           string
	report           strings.Builder
	completedReport  string
	skillConfig      []appServerSkillConfig
	o                Opts
}

func newAppServerParser(w io.WriteCloser, o Opts) *appServerParser {
	return &appServerParser{w: w, pending: make(map[string]chan jsonRPCMessage), done: make(chan struct{}), o: o}
}

func (p *appServerParser) summary() streamSummary {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.s.clone()
}

func (p *appServerParser) feed(line []byte) {
	var m jsonRPCMessage
	if len(line) > maxLineKept || json.Unmarshal(line, &m) != nil || m.JSONRPC != "" && m.JSONRPC != "2.0" {
		p.fail(errors.New("Codex app-server emitted a malformed JSON-RPC frame"))
		return
	}
	if len(m.ID) > 0 && string(m.ID) != "null" {
		if m.Method != "" {
			p.rejectServerRequest(m)
			return
		}
		if (len(m.Result) > 0) == (len(m.Error) > 0) {
			p.fail(errors.New("Codex app-server response must contain exactly one result or error"))
			return
		}
		key := string(m.ID)
		p.mu.Lock()
		ch := p.pending[key]
		delete(p.pending, key)
		if ch != nil && p.o.Context != nil && key == p.turnStartRequest && len(m.Error) == 0 {
			var response struct {
				Turn struct{ ID string } `json:"turn"`
			}
			if json.Unmarshal(m.Result, &response) == nil && response.Turn.ID != "" {
				p.turnID = response.Turn.ID
				p.o.Context.Injected()
			}
		}
		p.mu.Unlock()
		if ch == nil {
			p.fail(errors.New("Codex app-server returned an unknown JSON-RPC id"))
			return
		}
		ch <- m
		return
	}
	if m.Method == "" {
		p.fail(errors.New("Codex app-server emitted a frame without method or id"))
		return
	}
	p.notification(m.Method, m.Params)
}

func (p *appServerParser) rejectServerRequest(m jsonRPCMessage) {
	_ = p.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(m.ID), "error": map[string]any{"code": -32601, "message": "interactive server requests are not supported"}})
	p.fail(fmt.Errorf("Codex app-server requested unsupported interaction %q", m.Method))
}

func (p *appServerParser) notification(method string, raw json.RawMessage) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.s.Events++
	switch method {
	case "thread/started":
		var v struct {
			Thread struct{ ID, Model string } `json:"thread"`
		}
		if json.Unmarshal(raw, &v) == nil && v.Thread.ID != "" {
			p.s.Session, p.threadID = v.Thread.ID, v.Thread.ID
			if v.Thread.Model != "" {
				p.s.ObservedModel = v.Thread.Model
			}
		}
	case "turn/started":
		var v struct {
			ThreadID string `json:"threadId"`
			Turn     struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(raw, &v) == nil && v.ThreadID == p.threadID {
			p.turnID = v.Turn.ID
		}
	case "item/started":
		var v struct {
			ThreadID, TurnID string
			Item             struct{ Type, ID string }
		}
		if json.Unmarshal(raw, &v) == nil && v.ThreadID == p.threadID && v.TurnID == p.turnID {
			switch v.Item.Type {
			case "commandExecution", "fileChange", "mcpToolCall", "webSearch":
				p.s.ToolCalls++
				p.s.LastTools = append(p.s.LastTools, v.Item.Type)
				if len(p.s.LastTools) > lastToolsKept {
					p.s.LastTools = p.s.LastTools[1:]
				}
			}
		}
	case "item/agentMessage/delta":
		var v struct{ ThreadID, TurnID, Delta string }
		if json.Unmarshal(raw, &v) == nil && v.ThreadID == p.threadID && v.TurnID == p.turnID {
			p.report.WriteString(v.Delta)
		}
	case "item/completed":
		var v struct {
			ThreadID, TurnID string
			Item             struct{ Type, Text string }
		}
		if json.Unmarshal(raw, &v) == nil && v.ThreadID == p.threadID && v.TurnID == p.turnID && v.Item.Type == "agentMessage" && strings.TrimSpace(v.Item.Text) != "" {
			p.completedReport = v.Item.Text
		}
	case "model/rerouted":
		var v struct{ ThreadID, TurnID, ToModel string }
		if json.Unmarshal(raw, &v) == nil && v.ThreadID == p.threadID && v.TurnID == p.turnID && v.ToModel != "" {
			p.s.ObservedModel = v.ToModel
		}
	case "turn/completed":
		var v struct {
			ThreadID string `json:"threadId"`
			Turn     struct {
				ID, Status string
				Error      json.RawMessage
				Items      []struct{ Type, Text string }
			} `json:"turn"`
		}
		if json.Unmarshal(raw, &v) != nil || v.ThreadID != p.threadID || v.Turn.ID != p.turnID {
			return
		}
		report := strings.TrimSpace(firstNonEmpty(p.completedReport, p.report.String()))
		for _, item := range v.Turn.Items {
			if item.Type == "agentMessage" && strings.TrimSpace(item.Text) != "" {
				report = item.Text
			}
		}
		res := &claudeResult{Result: report, SessionID: p.threadID, NumTurns: p.s.ToolCalls}
		if report == "" {
			res.IsError = true
			res.Errors = append(res.Errors, "Codex app-server completed without a report")
		}
		if v.Turn.Status != "completed" {
			res.IsError = true
			res.Subtype = v.Turn.Status
			message := "Codex app-server turn " + v.Turn.Status
			if diagnostic := appServerTurnError(v.Turn.Error); diagnostic != "" {
				message += ": " + diagnostic
			}
			res.Errors = append(res.Errors, message)
		}
		if p.o.Native.JSONSchema != "" && report != "" {
			var structured json.RawMessage
			if json.Unmarshal([]byte(report), &structured) == nil {
				res.StructuredOutput = structured
			} else {
				res.IsError = true
				res.Errors = append(res.Errors, "Codex app-server returned invalid structured output")
			}
		}
		p.s.LastText, p.s.Result = report, res
		p.finishLocked(nil)
	}
}

func appServerTurnError(raw json.RawMessage) string {
	var v struct{ Message, AdditionalDetails string }
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	message := strings.TrimSpace(v.Message)
	if details := strings.TrimSpace(v.AdditionalDetails); details != "" && details != message {
		message = strings.TrimSpace(message + ": " + details)
	}
	return text.Truncate(text.OneLine(message), 500)
}

func (p *appServerParser) fail(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.finishLocked(err)
}

func (p *appServerParser) finishLocked(err error) {
	if p.err == nil {
		p.err = err
	}
	p.doneOnce.Do(func() { close(p.done); _ = p.w.Close() })
}

func (p *appServerParser) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > codexAppServerMaxFrame {
		return errors.New("Codex app-server request exceeds frame limit")
	}
	b = append(b, '\n')
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err = p.w.Write(b)
	return err
}

func (p *appServerParser) request(method string, params any) (json.RawMessage, error) {
	p.mu.Lock()
	p.nextID++
	id := strconv.Itoa(p.nextID)
	ch := make(chan jsonRPCMessage, 1)
	p.pending[id] = ch
	requestID := p.nextID
	if p.o.Context != nil && method == "turn/start" {
		p.turnStartRequest = id
	}
	p.mu.Unlock()
	if err := p.write(map[string]any{"jsonrpc": "2.0", "id": requestID, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case m := <-ch:
		if len(m.Error) > 0 && string(m.Error) != "null" {
			return nil, fmt.Errorf("Codex app-server %s failed: %s", method, m.Error)
		}
		if len(m.Result) == 0 {
			return nil, fmt.Errorf("Codex app-server %s response has no result", method)
		}
		return m.Result, nil
	case <-p.done:
		p.mu.Lock()
		err := p.err
		p.mu.Unlock()
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
}

func (p *appServerParser) start() {
	go func() {
		if err := p.initialize(); err != nil {
			p.fail(err)
		}
	}()
}

func (p *appServerParser) initialize() error {
	if err := p.initializeExactSkills(); err != nil {
		return err
	}
	roots := append([]string{p.o.Dir}, p.o.AddDirs...)
	params := appServerThreadParams(p.o, p.skillConfig)
	var threadRaw json.RawMessage
	var err error
	if p.o.Resume != "" {
		params["threadId"] = p.o.Resume
		threadRaw, err = p.request("thread/resume", params)
	} else {
		threadRaw, err = p.request("thread/start", params)
	}
	if err != nil {
		return err
	}
	var thread struct {
		Thread struct{ ID, Model string } `json:"thread"`
		Model  string                     `json:"model"`
	}
	if json.Unmarshal(threadRaw, &thread) != nil || thread.Thread.ID == "" {
		return errors.New("Codex app-server returned an invalid thread")
	}
	if p.o.Context != nil && p.o.Resume != "" && thread.Thread.ID != p.o.Resume {
		return errors.New("Codex app-server acknowledged a different native thread")
	}
	p.mu.Lock()
	p.threadID, p.s.Session = thread.Thread.ID, thread.Thread.ID
	p.s.ObservedModel = firstNonEmpty(thread.Model, thread.Thread.Model)
	p.mu.Unlock()
	turn := appServerTurnParams(p.o, thread.Thread.ID, roots)
	if p.o.Native.JSONSchema != "" {
		var schema any
		_ = json.Unmarshal([]byte(p.o.Native.JSONSchema), &schema)
		turn["outputSchema"] = schema
	}
	if p.o.Context != nil {
		p.o.Context.Dispatched()
	}
	turnRaw, err := p.request("turn/start", turn)
	if err != nil {
		return err
	}
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if json.Unmarshal(turnRaw, &started) != nil || started.Turn.ID == "" {
		return errors.New("Codex app-server returned an invalid turn")
	}
	p.mu.Lock()
	p.turnID = started.Turn.ID
	p.mu.Unlock()
	if p.o.OnTurnInput != nil {
		p.o.OnTurnInput(p.addInput)
	}
	return nil
}

func appServerTurnParams(o Opts, threadID string, roots []string) map[string]any {
	input := []any{map[string]any{"type": "text", "text": o.Task}}
	for _, image := range o.Native.Images {
		if image.Name != "" {
			name, _ := json.Marshal(image.Name)
			input = append(input, map[string]any{"type": "text", "text": "Image name: " + string(name)})
		}
		input = append(input, map[string]any{"type": "image", "url": "data:" + image.MediaType + ";base64," + base64.StdEncoding.EncodeToString(image.Data)})
	}
	return map[string]any{"threadId": threadID, "input": input, "cwd": o.Dir, "runtimeWorkspaceRoots": roots}
}

func (p *appServerParser) handshake() error {
	if _, err := p.request("initialize", map[string]any{"clientInfo": map[string]any{"name": "offload", "title": "Offload", "version": "1"}, "capabilities": map[string]any{"experimentalApi": true}}); err != nil {
		return err
	}
	return p.write(map[string]any{"jsonrpc": "2.0", "method": "initialized", "params": map[string]any{}})
}

func (p *appServerParser) initializeExactSkills() error {
	manifest, err := exactSkillManifest(p.o.Native.SkillRoots)
	if err != nil {
		return err
	}
	if err := p.handshake(); err != nil {
		return err
	}
	extraRoots := append([]string{}, p.o.Native.SkillRoots...)
	if _, err := p.request("skills/extraRoots/set", map[string]any{"extraRoots": extraRoots}); err != nil {
		return err
	}
	listed, err := p.request("skills/list", map[string]any{"cwds": []string{p.o.Dir}, "forceReload": true})
	if err != nil {
		return err
	}
	discovered, err := parseAppServerSkills(listed)
	if err != nil {
		return err
	}
	approved := make(map[string]bool, len(manifest.Paths))
	for _, path := range manifest.Paths {
		approved[path] = true
	}
	for _, skill := range discovered {
		if approved[skill.Path] && skill.Plugin {
			return errors.New("an approved Skill path is owned by a plugin")
		}
	}
	for _, path := range manifest.Paths {
		if err := p.writeSkillConfig(path, true); err != nil {
			return err
		}
	}
	for _, skill := range discovered {
		if !approved[skill.Path] {
			if err := p.writeSkillConfig(skill.Path, false); err != nil {
				return err
			}
		}
	}
	listed, err = p.request("skills/list", map[string]any{"cwds": []string{p.o.Dir}, "forceReload": true})
	if err != nil {
		return err
	}
	final, err := parseAppServerSkills(listed)
	if err != nil {
		return err
	}
	if err := validateExactAppServerSkills(final, manifest.Paths); err != nil {
		return err
	}
	p.skillConfig = make([]appServerSkillConfig, len(final))
	for i, skill := range final {
		p.skillConfig[i] = appServerSkillConfig{Path: skill.Path, Enabled: skill.Enabled}
	}
	sort.Slice(p.skillConfig, func(i, j int) bool { return p.skillConfig[i].Path < p.skillConfig[j].Path })
	return nil
}

func (p *appServerParser) writeSkillConfig(path string, enabled bool) error {
	raw, err := p.request("skills/config/write", map[string]any{"path": path, "enabled": enabled})
	if err != nil {
		return err
	}
	var response struct {
		EffectiveEnabled *bool `json:"effectiveEnabled"`
	}
	if json.Unmarshal(raw, &response) != nil || response.EffectiveEnabled == nil || *response.EffectiveEnabled != enabled {
		return errors.New("Codex app-server returned an invalid Skill configuration result")
	}
	return nil
}

type appServerSkillConfig struct {
	Path    string `json:"path"`
	Enabled bool   `json:"enabled"`
}

func appServerConfig(servers []NativeMCPServer, skills []appServerSkillConfig) map[string]any {
	mcp := make(map[string]any, len(servers))
	for _, s := range servers {
		mcp[s.Name] = map[string]any{"command": s.Command, "args": s.Args, "required": true}
	}
	config := append([]appServerSkillConfig{}, skills...)
	return map[string]any{"mcp_servers": mcp, "plugins": map[string]any{}, "apps": map[string]any{"_default": map[string]any{"enabled": false}}, "skills": map[string]any{"bundled": map[string]any{"enabled": false}, "config": config}, "cloud": map[string]any{"skills": map[string]any{"enabled": false}}, "project_doc_max_bytes": 0, "allow_login_shell": false}
}

func appServerThreadParams(o Opts, skills []appServerSkillConfig) map[string]any {
	roots := append([]string{o.Dir}, o.AddDirs...)
	config := appServerConfig(o.Native.MCPServers, skills)
	if o.Native.NativeProject {
		config["project_doc_max_bytes"] = 32768
		config["project_root_markers"] = []string{"AGENTS.md"}
	}
	sandbox := "danger-full-access"
	if o.Native.SharedWorkspace && !o.Native.NativeProject {
		sandbox = "read-only"
	}
	params := map[string]any{"cwd": o.Dir, "developerInstructions": string(o.Instructions), "approvalPolicy": "never", "sandbox": sandbox, "runtimeWorkspaceRoots": roots, "config": config}
	if o.Model != "" {
		params["model"] = o.Model
	}
	return params
}

type skillManifest struct {
	Paths []string
}

func exactSkillManifest(roots []string) (skillManifest, error) {
	manifest := skillManifest{Paths: []string{}}
	seen := make(map[string]bool, len(roots))
	for _, root := range roots {
		if !filepath.IsAbs(root) || filepath.Clean(root) != root || strings.ContainsRune(root, 0) {
			return skillManifest{}, errors.New("Skill roots must be clean absolute paths")
		}
		canonicalRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			return skillManifest{}, errors.New("approved Skill root cannot be resolved")
		}
		st, err := os.Stat(canonicalRoot)
		if err != nil || !st.IsDir() {
			return skillManifest{}, errors.New("approved Skill root must exist and be a directory")
		}
		path := filepath.Join(canonicalRoot, "SKILL.md")
		st, err = os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() {
			return skillManifest{}, errors.New("approved Skill root must contain its own regular SKILL.md")
		}
		if seen[path] {
			return skillManifest{}, errors.New("approved Skill paths must be canonically unique")
		}
		seen[path] = true
		manifest.Paths = append(manifest.Paths, path)
	}
	sort.Strings(manifest.Paths)
	return manifest, nil
}

type discoveredSkill struct {
	Path    string
	Enabled bool
	Plugin  bool
}

func parseAppServerSkills(raw json.RawMessage) ([]discoveredSkill, error) {
	if len(raw) == 0 || len(raw) > maxLineKept {
		return nil, errors.New("Codex app-server returned an invalid Skills list")
	}
	var list struct {
		Data *[]struct {
			Errors *[]json.RawMessage `json:"errors"`
			Skills *[]struct {
				Enabled  *bool
				Path     string
				PluginID json.RawMessage `json:"pluginId"`
			} `json:"skills"`
		}
	}
	if json.Unmarshal(raw, &list) != nil || list.Data == nil || len(*list.Data) != 1 {
		return nil, errors.New("Codex app-server returned an invalid Skills list")
	}
	var skills []discoveredSkill
	seen := map[string]bool{}
	for _, entry := range *list.Data {
		if entry.Errors == nil || entry.Skills == nil {
			return nil, errors.New("Codex app-server returned a malformed Skills inventory")
		}
		if len(*entry.Errors) > 0 {
			return nil, errors.New("Codex app-server reported a Skill discovery error")
		}
		if len(*entry.Skills) > 4096 || len(skills)+len(*entry.Skills) > 4096 {
			return nil, errors.New("Codex app-server Skills inventory exceeds limit")
		}
		for _, skill := range *entry.Skills {
			if skill.Enabled == nil || len(skill.PluginID) == 0 || !filepath.IsAbs(skill.Path) || filepath.Clean(skill.Path) != skill.Path || filepath.Base(skill.Path) != "SKILL.md" {
				return nil, errors.New("Codex app-server returned a malformed Skill declaration")
			}
			path, err := filepath.EvalSymlinks(skill.Path)
			if err != nil || filepath.Base(path) != "SKILL.md" {
				return nil, errors.New("discovered Skill path cannot be resolved")
			}
			st, err := os.Lstat(path)
			if err != nil || !st.Mode().IsRegular() {
				return nil, errors.New("discovered Skill path is not a regular file")
			}
			if seen[path] {
				return nil, errors.New("Codex app-server returned a duplicate canonical Skill path")
			}
			seen[path] = true
			plugin := string(skill.PluginID) != "null"
			if plugin {
				var pluginID string
				if json.Unmarshal(skill.PluginID, &pluginID) != nil || pluginID == "" {
					return nil, errors.New("Codex app-server returned a malformed Skill plugin identity")
				}
			}
			skills = append(skills, discoveredSkill{Path: path, Enabled: *skill.Enabled, Plugin: plugin})
		}
	}
	return skills, nil
}

func validateExactAppServerSkills(skills []discoveredSkill, paths []string) error {
	want := make(map[string]bool, len(paths))
	for _, path := range paths {
		want[path] = true
	}
	got := make(map[string]bool, len(paths))
	for _, skill := range skills {
		if !skill.Enabled {
			continue
		}
		if skill.Plugin {
			return errors.New("plugin-provided Skill remained enabled")
		}
		if !want[skill.Path] {
			return fmt.Errorf("unexpected Skill remained enabled: %s", skill.Path)
		}
		got[skill.Path] = true
	}
	for _, path := range paths {
		if !got[path] {
			return fmt.Errorf("approved Skill was not enabled: %s", path)
		}
	}
	return nil
}

func (p *appServerParser) interruptAndWait(wait time.Duration) {
	p.mu.Lock()
	threadID, turnID := p.threadID, p.turnID
	p.mu.Unlock()
	if threadID == "" || turnID == "" {
		return
	}
	p.mu.Lock()
	p.nextID++
	id := p.nextID
	key := strconv.Itoa(id)
	response := make(chan jsonRPCMessage, 1)
	p.pending[key] = response
	p.mu.Unlock()
	if err := p.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": "turn/interrupt", "params": map[string]any{"threadId": threadID, "turnId": turnID}}); err != nil {
		p.fail(err)
		return
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	select {
	case m := <-response:
		if len(m.Error) > 0 && string(m.Error) != "null" {
			p.fail(fmt.Errorf("Codex app-server turn/interrupt failed: %s", m.Error))
			return
		}
	case <-p.done:
		return
	case <-deadline.C:
		return
	}
	select {
	case <-p.done:
	case <-deadline.C:
	}
}
