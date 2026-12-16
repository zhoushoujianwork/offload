package worker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

// ErrTurnClosed reports that a run no longer accepts user input. The message
// was not taken.
var ErrTurnClosed = errors.New("the native turn no longer accepts input")

// MaxTurnInput bounds one added user message.
const MaxTurnInput = 256 << 10

func checkTurnInput(text string) error {
	if strings.TrimSpace(text) == "" || len(text) > MaxTurnInput {
		return errors.New("turn input must be nonempty and fit 256KiB")
	}
	return nil
}

// claudeTurnInput owns the stdin of a Claude process started with
// --input-format stream-json. Claude Code gives a message that arrives while a
// turn runs to the model as a system-role message inside the conversation, and
// some gateways drop that role without an error, so the message would be lost
// unnoticed. Added messages are therefore held here and written only after the
// running turn reported its result, as one ordinary user message: Claude then
// answers them in a further turn of the same process. The input ends at the
// first result that finds nothing held.
type claudeTurnInput struct {
	mu     sync.Mutex
	w      io.WriteCloser
	held   []string
	closed bool
}

func claudeUserLine(texts ...string) []byte {
	content := make([]any, len(texts))
	for i, text := range texts {
		content[i] = map[string]any{"type": "text", "text": text}
	}
	raw, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}})
	return append(raw, '\n')
}

// start writes the first input and then gives the caller the add function.
func (c *claudeTurnInput) start(first []byte, ready func(func(string) error)) {
	c.mu.Lock()
	go func() {
		c.writeLocked(first)
		c.mu.Unlock()
		if ready != nil {
			ready(c.add)
		}
	}()
}

func (c *claudeTurnInput) writeControl(line []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writeLocked(line)
}

func (c *claudeTurnInput) writeLocked(line []byte) error {
	if c.closed {
		return ErrTurnClosed
	}
	_, err := c.w.Write(line)
	if err != nil {
		// The process is gone or going; the run fails without a result.
		c.closed = true
		_ = c.w.Close()
	}
	return err
}

// add holds the message for the turn after the running one.
func (c *claudeTurnInput) add(text string) error {
	if err := checkTurnInput(text); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ErrTurnClosed
	}
	c.held = append(c.held, text)
	return nil
}

// turnEnded runs after each result: held messages start the next turn, and
// with none held the input ends so that the process exits.
func (c *claudeTurnInput) turnEnded() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.held) == 0 {
		c.closeLocked()
		return
	}
	held := c.held
	c.held = nil
	c.writeLocked(claudeUserLine(held...))
}

func (c *claudeTurnInput) closeLocked() {
	if !c.closed {
		c.closed = true
		_ = c.w.Close()
	}
}

// close ends the input when the attempt ends.
func (c *claudeTurnInput) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closeLocked()
}

// mergeClaudeResults folds the result of a further turn of the same process
// into the earlier one. Reports are joined in order and an earlier failure is
// kept. Cost and modelUsage are process totals, so the later values stand;
// usage covers one turn, so it is summed.
func mergeClaudeResults(prev, next claudeResult) claudeResult {
	out := next
	if a, b := strings.TrimSpace(prev.Result), strings.TrimSpace(next.Result); a != "" && b != "" {
		out.Result = a + "\n\n" + b
	} else if b == "" {
		out.Result = prev.Result
	}
	out.NumTurns += prev.NumTurns
	out.DurationMs += prev.DurationMs
	out.Errors = append(append([]string(nil), prev.Errors...), next.Errors...)
	if prev.IsError {
		out.IsError = true
		out.Subtype = prev.Subtype
		out.ErrorKind = firstNonEmpty(prev.ErrorKind, next.ErrorKind)
	}
	type counters struct {
		Input  *int64 `json:"input_tokens"`
		Output *int64 `json:"output_tokens"`
		Read   *int64 `json:"cache_read_input_tokens"`
		Write  *int64 `json:"cache_creation_input_tokens"`
	}
	var a, b counters
	if json.Unmarshal(prev.RawUsage, &a) != nil || json.Unmarshal(next.RawUsage, &b) != nil {
		out.RawUsage = nil // An unreadable part leaves the sum unavailable, never understated.
		return out
	}
	sum := func(x, y *int64) *int64 {
		if x == nil || y == nil {
			return nil
		}
		total, ok := addInt64(*x, *y)
		if !ok {
			return nil
		}
		return &total
	}
	zero := func(x *int64) *int64 {
		if x == nil {
			return new(int64)
		}
		return x
	}
	out.RawUsage, _ = json.Marshal(counters{Input: sum(a.Input, b.Input), Output: sum(a.Output, b.Output),
		Read: sum(zero(a.Read), zero(b.Read)), Write: sum(zero(a.Write), zero(b.Write))})
	return out
}

// addInput adds a user message to the running Codex turn with turn/steer. An
// error response means the server did not take the message.
func (p *appServerParser) addInput(text string) error {
	if err := checkTurnInput(text); err != nil {
		return err
	}
	p.mu.Lock()
	select {
	case <-p.done:
		p.mu.Unlock()
		return ErrTurnClosed
	default:
	}
	threadID, turnID := p.threadID, p.turnID
	p.nextID++
	id := p.nextID
	key := fmt.Sprint(id)
	response := make(chan jsonRPCMessage, 1)
	p.pending[key] = response
	p.mu.Unlock()
	err := p.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": "turn/steer", "params": map[string]any{
		"threadId": threadID, "expectedTurnId": turnID, "input": []any{map[string]any{"type": "text", "text": text}}}})
	if err != nil {
		p.mu.Lock()
		delete(p.pending, key)
		p.mu.Unlock()
		select {
		case <-p.done:
			return ErrTurnClosed // The input was closed before the write.
		default:
			return fmt.Errorf("turn input was not confirmed: %w", err)
		}
	}
	var m jsonRPCMessage
	select {
	case m = <-response:
	case <-p.done:
		// A response read before the turn ended is already in the channel.
		select {
		case m = <-response:
		default:
			return ErrTurnClosed
		}
	}
	if len(m.Error) > 0 && string(m.Error) != "null" {
		return fmt.Errorf("%w: %s", ErrTurnClosed, m.Error)
	}
	var accepted struct {
		TurnID string `json:"turnId"`
	}
	if json.Unmarshal(m.Result, &accepted) == nil && accepted.TurnID != "" {
		p.mu.Lock()
		p.turnID = accepted.TurnID
		p.mu.Unlock()
	}
	return nil
}
