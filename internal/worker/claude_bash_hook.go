package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/zhoushoujianwork/offload/internal/proc"
)

const (
	claudeHookInitID   = "offload-bash-hook-init"
	claudeHookID       = "offload-bash-hook"
	claudeHookTimeout  = 10 * time.Second
	claudeHookMaxFrame = 1 << 20
)

type claudeHookFrame struct {
	Type      string `json:"type"`
	RequestID string `json:"request_id"`
	Request   struct {
		Subtype    string          `json:"subtype"`
		CallbackID string          `json:"callback_id"`
		Input      json.RawMessage `json:"input"`
	} `json:"request"`
	Response struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
		Result    struct {
			HooksApplied bool `json:"hooks_applied"`
		} `json:"response"`
	} `json:"response"`
}

type claudeBashControl struct {
	input   *claudeTurnInput
	hook    BashPreToolUseHook
	frames  chan claudeHookFrame
	applied chan struct{}
	fail    context.CancelCauseFunc
}

// consume runs under the output lock and only enqueues control frames. The
// command and its reply run on the control goroutine, outside output capture.
func (c *claudeBashControl) consume(line []byte) bool {
	if !bytes.Contains(line, []byte(`"control_`)) {
		return false
	}
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(line, &head) != nil || !strings.HasPrefix(head.Type, "control_") {
		return false
	}
	if len(line) > claudeHookMaxFrame {
		c.fail(errors.New("Claude Bash hook control frame exceeded its size limit"))
		return true
	}
	switch head.Type {
	case "control_request", "control_response":
		var frame claudeHookFrame
		if json.Unmarshal(line, &frame) != nil {
			c.fail(errors.New("invalid Claude Bash hook control frame"))
			return true
		}
		select {
		case c.frames <- frame:
		default:
			c.fail(errors.New("Claude Bash hook control queue is full"))
		}
	}
	return true
}

func (c *claudeBashControl) send(message map[string]any) error {
	line, err := json.Marshal(message)
	if err != nil {
		return err
	}
	return c.input.writeControl(append(line, '\n'))
}

func (c *claudeBashControl) run(ctx context.Context, cmd *exec.Cmd, first []byte, ready func(func(string) error)) error {
	if err := c.send(map[string]any{
		"type": "control_request", "request_id": claudeHookInitID,
		"request": map[string]any{
			"subtype": "initialize",
			"hooks": map[string]any{"PreToolUse": []map[string]any{
				{"matcher": "Bash", "hookCallbackIds": []string{claudeHookID}, "timeout": 60, "onFailure": "block"},
			}},
		},
	}); err != nil {
		return fmt.Errorf("start Claude Bash hook registration: %w", err)
	}
	timer := time.NewTimer(claudeHookTimeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil
	case <-timer.C:
		return errors.New("Claude Bash hook registration timed out")
	case frame := <-c.frames:
		if frame.Type != "control_response" || frame.Response.RequestID != claudeHookInitID ||
			frame.Response.Subtype != "success" || !frame.Response.Result.HooksApplied {
			return errors.New("Claude did not confirm Bash hook registration")
		}
	}
	timer.Stop()
	close(c.applied)
	c.input.start(first, ready)

	ctx, cancel := context.WithCancel(ctx)
	var pending sync.WaitGroup
	defer func() {
		cancel()
		pending.Wait()
	}()
	active := make(chan struct{}, cap(c.frames))
	for {
		select {
		case <-ctx.Done():
			return nil
		case frame := <-c.frames:
			if frame.Type != "control_request" || frame.RequestID == "" ||
				frame.Request.Subtype != "hook_callback" || frame.Request.CallbackID != claudeHookID {
				err := errors.New("unexpected Claude Bash hook control message")
				c.fail(err)
				return err
			}
			select {
			case active <- struct{}{}:
			default:
				err := errors.New("too many simultaneous Claude Bash hook requests")
				c.fail(err)
				return err
			}
			pending.Add(1)
			go func() {
				defer pending.Done()
				defer func() { <-active }()
				decision := runClaudeBashHook(ctx, c.hook, cmd.Dir, cmd.Env, frame.Request.Input)
				if ctx.Err() != nil {
					return
				}
				if err := c.send(map[string]any{
					"type": "control_response",
					"response": map[string]any{
						"subtype": "success", "request_id": frame.RequestID, "response": decision,
					},
				}); err != nil && ctx.Err() == nil {
					c.fail(fmt.Errorf("reply to Claude Bash hook request: %w", err))
				}
			}()
		}
	}
}

func bashHookDeny(reason string) map[string]any {
	return map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason,
	}}
}

func runClaudeBashHook(ctx context.Context, hook BashPreToolUseHook, dir string, env []string, input json.RawMessage) map[string]any {
	var event struct {
		Event    string `json:"hook_event_name"`
		ToolName string `json:"tool_name"`
		Input    struct {
			Command *string `json:"command"`
		} `json:"tool_input"`
	}
	if json.Unmarshal(input, &event) != nil || event.Event != "PreToolUse" || event.ToolName != "Bash" || event.Input.Command == nil {
		return bashHookDeny("invalid Claude Bash hook input")
	}

	hookCtx, cancel := context.WithTimeout(ctx, claudeHookTimeout)
	defer cancel()
	cmd := exec.CommandContext(hookCtx, hook.Command, hook.Args...)
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdin = bytes.NewReader(input)
	var output cappedBuffer
	cmd.Stdout = &output
	cmd.WaitDelay = 100 * time.Millisecond
	proc.Prepare(cmd)
	cmd.Cancel = func() error {
		if proc.Supported {
			(proc.Group{PID: cmd.Process.Pid, PGID: cmd.Process.Pid}).Kill()
		}
		err := cmd.Process.Kill()
		if errors.Is(err, os.ErrProcessDone) {
			return os.ErrProcessDone
		}
		return err
	}
	if err := cmd.Start(); err != nil {
		return bashHookDeny("caller Bash hook failed to start")
	}
	group := proc.Started(cmd)
	err := cmd.Wait()
	if proc.Supported && group.Alive() {
		group.Kill()
	}
	if hookCtx.Err() != nil {
		return bashHookDeny("caller Bash hook timed out or was canceled")
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 2 {
			return bashHookDeny("caller Bash hook denied this command")
		}
		return bashHookDeny("caller Bash hook failed")
	}
	raw := output.String()
	if strings.TrimSpace(raw) == "" && len(raw) < maxStderrKept {
		return map[string]any{}
	}
	var decision struct {
		Specific *struct {
			Event string `json:"hookEventName"`
			Mode  string `json:"permissionDecision"`
		} `json:"hookSpecificOutput"`
	}
	var fields map[string]json.RawMessage
	if len(raw) < maxStderrKept && json.Unmarshal([]byte(raw), &fields) == nil && fields != nil {
		if len(fields) == 0 {
			return map[string]any{}
		}
		if len(fields) == 1 && json.Unmarshal([]byte(raw), &decision) == nil && decision.Specific != nil &&
			decision.Specific.Event == "PreToolUse" && decision.Specific.Mode == "deny" {
			return bashHookDeny("caller Bash hook denied this command")
		}
	}
	return bashHookDeny("caller Bash hook returned an invalid decision")
}
