package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
)

// ManagedAccount is a credential-free account reference. The model service
// independently enforces access and request limits for each reference.
type ManagedAccount struct {
	ID       string   `json:"id"`
	Models   []string `json:"models"`
	Disabled bool     `json:"disabled,omitempty"`
}

type ManagedPoolConfig struct {
	DefaultModel   string           `json:"default_model"`
	DefaultAccount string           `json:"default_account,omitempty"`
	Accounts       []ManagedAccount `json:"accounts"`
}

// ManagedModelPool selects accounts for managed Messages API turns. Native
// profile routing remains independent.
type ManagedModelPool struct {
	client ManagedModelClient
	config ManagedPoolConfig
	next   atomic.Uint64
}

func NewManagedModelPool(client ManagedModelClient, cfg ManagedPoolConfig) (*ManagedModelPool, error) {
	if cfg.DefaultModel == "" || len(cfg.Accounts) == 0 {
		return nil, errors.New("managed models require accounts and a default model")
	}
	cfg.Accounts = slices.Clone(cfg.Accounts)
	seen := make(map[string]bool, len(cfg.Accounts))
	for i, account := range cfg.Accounts {
		if account.ID == "" || seen[account.ID] || len(account.Models) == 0 {
			return nil, errors.New("invalid or duplicate managed account")
		}
		seen[account.ID] = true
		cfg.Accounts[i].Models = slices.Clone(account.Models)
	}
	if cfg.DefaultAccount != "" && !seen[cfg.DefaultAccount] {
		return nil, errors.New("unknown default managed account")
	}
	return &ManagedModelPool{client: client, config: cfg}, nil
}

type ManagedModelSelection struct {
	Account string `json:"account"`
	Model   string `json:"model"`
}

// Select resolves an explicit account if given, then prefers the eligible
// default account, then rotates among enabled accounts offering the model.
func (p *ManagedModelPool) Select(selection ManagedModelSelection) (ManagedModelSelection, error) {
	if selection.Model == "" {
		selection.Model = p.config.DefaultModel
	}
	var eligible []string
	for _, a := range p.config.Accounts {
		if !a.Disabled && slices.Contains(a.Models, selection.Model) {
			eligible = append(eligible, a.ID)
		}
	}
	if selection.Account != "" {
		if slices.Contains(eligible, selection.Account) {
			return selection, nil
		}
		return ManagedModelSelection{}, ErrModelProviderUnavailable
	}
	if len(eligible) == 0 {
		return ManagedModelSelection{}, ErrModelProviderUnavailable
	}
	if slices.Contains(eligible, p.config.DefaultAccount) {
		selection.Account = p.config.DefaultAccount
	} else {
		selection.Account = eligible[(p.next.Add(1)-1)%uint64(len(eligible))]
	}
	return selection, nil
}

type ManagedTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type ManagedMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// ManagedTurn carries history belonging to a single conversation. Continuing
// callers supply the previous result's messages and its resolved selection.
type ManagedTurn struct {
	Selection ManagedModelSelection
	Messages  []ManagedMessage
	System    string
	MaxTokens int
	Tools     []ManagedTool
	CallTool  func(context.Context, string, json.RawMessage) (string, error)
}

type ManagedTurnResult struct {
	Selection     ManagedModelSelection
	Messages      []ManagedMessage
	Text          string
	StopReason    string
	ObservedModel string
}

// RunTurn keeps the tool loop in the SDK caller's process. It never replays a
// submitted request on another account, including after a tool has run.
func (p *ManagedModelPool) RunTurn(ctx context.Context, turn ManagedTurn) (ManagedTurnResult, error) {
	selection, err := p.Select(turn.Selection)
	if err != nil {
		return ManagedTurnResult{}, err
	}
	return runManagedTurn(ctx, selection, turn, p.client.Message)
}

func runManagedTurn(ctx context.Context, selection ManagedModelSelection, turn ManagedTurn, invoke func(context.Context, string, json.RawMessage) (json.RawMessage, error)) (ManagedTurnResult, error) {
	result := ManagedTurnResult{Selection: selection, Messages: slices.Clone(turn.Messages)}
	toolNames := make(map[string]bool, len(turn.Tools))
	for _, tool := range turn.Tools {
		if tool.Name == "" || toolNames[tool.Name] || !json.Valid(tool.InputSchema) || turn.CallTool == nil {
			return result, errors.New("invalid managed turn tool definition")
		}
		toolNames[tool.Name] = true
	}
	for step := 0; step < 32; step++ {
		request, err := json.Marshal(struct {
			Model     string           `json:"model"`
			MaxTokens int              `json:"max_tokens"`
			Messages  []ManagedMessage `json:"messages"`
			System    string           `json:"system,omitempty"`
			Tools     []ManagedTool    `json:"tools,omitempty"`
		}{selection.Model, turn.MaxTokens, result.Messages, turn.System, turn.Tools})
		if err != nil {
			return result, err
		}
		raw, err := invoke(ctx, selection.Account, request)
		if err != nil {
			return result, err
		}
		var reply struct {
			Content    json.RawMessage `json:"content"`
			StopReason string          `json:"stop_reason"`
			Model      string          `json:"model"`
		}
		if json.Unmarshal(raw, &reply) != nil || len(reply.Content) == 0 || reply.StopReason == "" {
			return result, errors.New("invalid managed model reply")
		}
		var blocks []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal(reply.Content, &blocks); err != nil {
			return result, errors.New("invalid managed model content")
		}
		result.Messages = append(result.Messages, ManagedMessage{Role: "assistant", Content: reply.Content})
		result.StopReason = reply.StopReason
		if reply.Model != "" {
			result.ObservedModel = reply.Model
		}
		type toolResult struct {
			Type      string `json:"type"`
			ToolUseID string `json:"tool_use_id"`
			Content   string `json:"content"`
			IsError   bool   `json:"is_error,omitempty"`
		}
		var outputs []toolResult
		for _, block := range blocks {
			switch block.Type {
			case "text":
				result.Text += block.Text
			case "tool_use":
				if reply.StopReason != "tool_use" || !toolNames[block.Name] || block.ID == "" || !json.Valid(block.Input) {
					return result, errors.New("invalid or unauthorized managed tool request")
				}
				outputs = append(outputs, toolResult{Type: "tool_result", ToolUseID: block.ID})
			}
		}
		if reply.StopReason != "tool_use" {
			return result, nil
		}
		if len(outputs) == 0 {
			return result, errors.New("managed model requested tools without a tool call")
		}
		seen := make(map[string]bool, len(outputs))
		for _, output := range outputs {
			if seen[output.ToolUseID] {
				return result, errors.New("duplicate managed tool call ID")
			}
			seen[output.ToolUseID] = true
		}
		i := 0
		for _, block := range blocks {
			if block.Type != "tool_use" {
				continue
			}
			if err := ctx.Err(); err != nil {
				return result, err
			}
			value, toolErr := turn.CallTool(ctx, block.Name, block.Input)
			if toolErr != nil {
				outputs[i].IsError = true
				value = "tool execution failed"
			}
			if len(value) > 128<<10 {
				value = value[:128<<10] + "\n[tool output truncated]"
			}
			outputs[i].Content = value
			i++
		}
		content, err := json.Marshal(outputs)
		if err != nil {
			return result, fmt.Errorf("encode managed tool results: %w", err)
		}
		result.Messages = append(result.Messages, ManagedMessage{Role: "user", Content: content})
	}
	return result, errors.New("managed turn reached its tool step limit")
}
