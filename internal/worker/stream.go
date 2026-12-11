package worker

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/zhoushoujianwork/offload/internal/history"
	"github.com/zhoushoujianwork/offload/internal/text"
)

// streamSummary is what survives of a `claude -p --output-format stream-json` run. The final
// "result" event only exists when the worker finishes by itself; a worker killed by the timeout
// leaves just the events below, which is still enough to resume its session.
type streamSummary struct {
	ObservedModel       string
	Session             string
	Events              int
	ToolCalls           int
	Denials             int
	LastText            string
	LastTools           []string
	Result              *claudeResult
	AgyUsage            *history.TokenUsage
	AgyUsageUnavailable string
}

const lastToolsKept = 5

// claudeParser folds `claude -p --output-format stream-json` events into a streamSummary.
type claudeParser struct {
	providerKind string
	s            streamSummary
	stopped      bool // an undecodable line was seen; later lines are ignored
	// onResult, when set, is called after each result event. A process that
	// takes added input can report more than one result.
	onResult func()
}

func (p *claudeParser) summary() streamSummary { return p.s.clone() }

// clone copies the fields a caller could otherwise see change underneath it.
func (s streamSummary) clone() streamSummary {
	s.LastTools = append([]string(nil), s.LastTools...)
	if s.AgyUsage != nil {
		u := *s.AgyUsage
		s.AgyUsage = &u
	}
	return s
}

// feed handles one event line. Like the one-shot decoder it replaces, it stops at the first line
// that is not valid JSON, which for a killed worker is a truncated final line.
func (p *claudeParser) feed(line []byte) {
	if p.stopped {
		return
	}
	if !json.Valid(line) {
		p.stopped = true
		return
	}
	var head struct {
		Type      string          `json:"type"`
		Subtype   string          `json:"subtype"`
		SessionID string          `json:"session_id"`
		Message   json.RawMessage `json:"message"`
	}
	if json.Unmarshal(line, &head) != nil {
		return
	}
	s := &p.s
	s.Events++
	if s.Session == "" {
		s.Session = head.SessionID
	}
	switch head.Type {
	case "result":
		var r claudeResult
		if json.Unmarshal(line, &r) == nil {
			if r.IsError {
				r.ErrorKind = terminalProviderKind(line, p.providerKind, append(r.Errors, r.Result)...)
			}
			if s.Result != nil {
				r = mergeClaudeResults(*s.Result, r)
			}
			s.Result = &r
			if p.onResult != nil {
				p.onResult()
			}
		}
	case "system":
		if head.Subtype == "permission_denied" {
			s.Denials++
		}
	case "error":
		p.providerKind = providerErrorKind(line)
	case "assistant":
		p.providerKind = providerErrorKind(line)
		s.addAssistant(head.Message)
	}
}

// parseStream reads a complete stream-json output.
func parseStream(out []byte) streamSummary { return parseAll(&claudeParser{}, out) }

func (s *streamSummary) addAssistant(message json.RawMessage) {
	var m struct {
		Model   string `json:"model"`
		Content []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
	}
	if json.Unmarshal(message, &m) != nil {
		return
	}
	if m.Model != "" && !strings.HasPrefix(m.Model, "<") {
		s.ObservedModel = m.Model
	}
	for _, b := range m.Content {
		switch b.Type {
		case "text":
			if t := strings.TrimSpace(b.Text); t != "" {
				s.LastText = t
			}
		case "tool_use":
			s.ToolCalls++
			s.LastTools = append(s.LastTools, b.Name+" "+text.Truncate(text.OneLine(string(b.Input)), 100))
			if len(s.LastTools) > lastToolsKept {
				s.LastTools = s.LastTools[1:]
			}
		}
	}
}

// resumeHint tells a supervising agent how to recover the work of an interrupted run.
func (s streamSummary) resumeHint() string {
	if s.Session == "" {
		return ""
	}
	return "; resume with: " + resumeCommand(s.Session)
}

// resumeCommand is the command that continues a stopped session with a request for its report.
func resumeCommand(session string) string {
	return fmt.Sprintf(`offload -r %s "stop exploring and report what you already found"`, session)
}

// progress describes what the worker did before it stopped, so an interrupted run is not a blank.
func (s streamSummary) progress() string {
	if s.Events == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\nBefore stopping the worker made %d tool calls and had %d permission denials.", s.ToolCalls, s.Denials)
	if s.LastText != "" {
		fmt.Fprintf(&b, "\nLast worker text:\n%s", text.Truncate(s.LastText, 2000))
	}
	if len(s.LastTools) > 0 {
		b.WriteString("\nLast tool calls:")
		for _, t := range s.LastTools {
			fmt.Fprintf(&b, "\n- %s", t)
		}
	}
	return b.String()
}
