package execution

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhoushoujianwork/offload/internal/worker"
)

// NativeHistoryOptions selects the recent turns ReadNativeHistory returns.
type NativeHistoryOptions struct {
	// EnvironmentDirectory is the Root of an environment created by
	// NewEnvironment or NewEnvironmentAt. It must pass the same private,
	// symlink-free layout validation that guards execution.
	EnvironmentDirectory string
	// Backend is "claude" or "codex". Any other value, including "", is
	// rejected as unsupported.
	Backend string
	// Since keeps only turns whose request was recorded at or after it. The
	// zero value keeps every turn.
	Since time.Time
	// Limit is the largest number of turns returned. Zero means 20; values above
	// 100 are reduced to 100. A negative value is rejected.
	Limit int
}

// NativeTurn is one conversation turn read from a native session file.
type NativeTurn struct {
	// SessionID is the native session identifier from the session file name.
	SessionID string
	// At is the time (UTC) the native log recorded the turn's request.
	At time.Time
	// Status is "completed", "pending", "failed" or "interrupted". "pending"
	// means the log holds no completion evidence, which is also how a turn that
	// is still running appears. "failed" and "interrupted" are reported only
	// when the native log records an error or an abort for the turn.
	Status string
	// Request is the user's text. Response is the visible assistant text, with
	// the end kept when it is longer than the text cap. A cut text carries a
	// "[truncated]" marker.
	Request, Response string
}

// Native turn statuses.
const (
	nativeCompleted   = "completed"
	nativePending     = "pending"
	nativeFailed      = "failed"
	nativeInterrupted = "interrupted"
)

// nativeHistoryLimits bounds every read. It is a variable only so tests can
// lower the limits.
var nativeHistoryLimits = struct {
	DefaultTurns, MaxTurns, Text, Entries int
	Line, Window, Total                   int64
}{DefaultTurns: 20, MaxTurns: 100, Text: 32 << 10, Entries: 10000, Line: 16 << 20, Window: 32 << 20, Total: 256 << 20}

// nativeClockSlack covers coarse file system timestamps when a file's
// modification time is compared with the time its records carry.
const nativeClockSlack = 2 * time.Second

var (
	errNativeUnsupported = errors.New("native history: unsupported")
	errNativeUnsafe      = errors.New("native history: unsafe location")
	errNativeInvalid     = errors.New("native history: invalid data")
	errNativeLimit       = errors.New("native history: limit exceeded")
)

// nativeError never carries file contents, only a relative path and line number.
func nativeError(kind error, format string, args ...any) error {
	return fmt.Errorf("%w: %s", kind, fmt.Sprintf(format, args...))
}

const nativeUUID = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`

var (
	claudeSessionFile = regexp.MustCompile(`^(` + nativeUUID + `)\.jsonl$`)
	codexSessionFile  = regexp.MustCompile(`^rollout-\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}-(` + nativeUUID + `)\.jsonl$`)
	yearDirectory     = regexp.MustCompile(`^\d{4}$`)
	pairDirectory     = regexp.MustCompile(`^\d{2}$`)
)

// ReadNativeHistory reads the most recent conversation turns of the original
// native Claude or Codex session files inside an isolated environment, newest
// first. It reads only conversation user text and visible assistant text. Tool
// calls and results, reasoning, injected instructions and configuration are
// never returned, and no file other than session files is opened.
//
// Claude session files live at claude/projects/<project>/<uuid>.jsonl. Codex
// rollouts live at codex/sessions/YYYY/MM/DD/rollout-<time>-<uuid>.jsonl. The
// environment root, every directory above a session file and the file itself
// must not be a symbolic link. A session file at the wrong depth, a duplicate
// session id, an identity mismatch, a corrupt complete line, an oversize line
// and an exceeded read budget are errors; the result is then nil. A final line
// without a newline that is not yet valid JSON is a write in progress and is
// ignored. A session file larger than the read window is read from its tail.
// Native logs are append-only, so a file last modified before Since or before
// the oldest turn already collected is not opened.
//
// Claude marks a turn completed on a later cost-state record or on an
// assistant stop_reason of end_turn or stop_sequence, failed on an API error
// message, and interrupted on Claude Code's interruption marker. Codex marks a
// turn completed on task_complete, failed on an error event and interrupted on
// turn_aborted. A Codex turn without any user message is not a conversation
// turn and is skipped. Offload's own worker wrapper, "Project instructions
// from ..." or "You are a worker ..." followed by "\nTask:\n", is cut from a
// Codex request when both markers are present.
func ReadNativeHistory(ctx context.Context, options NativeHistoryOptions) ([]NativeTurn, error) {
	if ctx == nil {
		return nil, errors.New("native history requires a context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if options.Backend != "claude" && options.Backend != "codex" {
		return nil, nativeError(errNativeUnsupported, "backend %q has no native history reader", options.Backend)
	}
	limit := options.Limit
	switch {
	case limit < 0:
		return nil, nativeError(errNativeInvalid, "limit must not be negative")
	case limit == 0:
		limit = nativeHistoryLimits.DefaultTurns
	case limit > nativeHistoryLimits.MaxTurns:
		limit = nativeHistoryLimits.MaxTurns
	}
	root := options.EnvironmentDirectory
	if err := worker.ValidateEnvironment(root); err != nil {
		return nil, nativeError(errNativeUnsafe, "environment: %v", err)
	}
	files, err := discoverNativeFiles(ctx, root, options.Backend)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(files, func(i, j int) bool {
		if !files[i].modified.Equal(files[j].modified) {
			return files[i].modified.After(files[j].modified)
		}
		return files[i].rel < files[j].rel
	})
	var turns []NativeTurn
	remaining := nativeHistoryLimits.Total
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !options.Since.IsZero() && file.modified.Add(nativeClockSlack).Before(options.Since) {
			break
		}
		if len(turns) >= limit && file.modified.Add(nativeClockSlack).Before(turns[limit-1].At) {
			break
		}
		read, err := readNativeTurns(ctx, file, options.Backend, &remaining)
		if err != nil {
			return nil, err
		}
		for i := len(read) - 1; i >= 0; i-- {
			if options.Since.IsZero() || !read[i].At.Before(options.Since) {
				turns = append(turns, read[i])
			}
		}
		sort.SliceStable(turns, func(i, j int) bool { return turns[i].At.After(turns[j].At) })
		if len(turns) > limit {
			turns = turns[:limit]
		}
	}
	return turns, nil
}

type nativeFile struct {
	path, rel, session string
	modified           time.Time
}

type nativeDiscovery struct {
	ctx      context.Context
	root     string
	leaf     int
	name     *regexp.Regexp
	dirNames []*regexp.Regexp // by level; nil accepts any name
	budget   int
	seen     map[string]string
	files    []nativeFile
}

func discoverNativeFiles(ctx context.Context, root, backend string) ([]nativeFile, error) {
	d := &nativeDiscovery{ctx: ctx, root: root, budget: nativeHistoryLimits.Entries, seen: map[string]string{}}
	base := filepath.Join(root, "claude", "projects")
	if backend == "claude" {
		d.leaf, d.name, d.dirNames = 1, claudeSessionFile, []*regexp.Regexp{nil}
	} else {
		base = filepath.Join(root, "codex", "sessions")
		d.leaf, d.name, d.dirNames = 3, codexSessionFile, []*regexp.Regexp{yearDirectory, pairDirectory, pairDirectory}
	}
	if err := d.walk(base, 0); err != nil {
		return nil, err
	}
	return d.files, nil
}

func (d *nativeDiscovery) rel(path string) string {
	if rel, err := filepath.Rel(d.root, path); err == nil {
		return filepath.ToSlash(rel)
	}
	return "environment"
}

func (d *nativeDiscovery) walk(path string, level int) error {
	entries, err := d.list(path)
	if err != nil {
		if level == 0 && errors.Is(err, fs.ErrNotExist) {
			return nil // the backend has not written a session yet
		}
		return err
	}
	for _, entry := range entries {
		if err := d.ctx.Err(); err != nil {
			return err
		}
		child := filepath.Join(path, entry.Name())
		kind := entry.Type()
		if kind&fs.ModeSymlink != 0 {
			return nativeError(errNativeUnsafe, "%s is a symbolic link", d.rel(child))
		}
		match := d.name.FindStringSubmatch(entry.Name())
		if level == d.leaf {
			if match == nil {
				continue
			}
			if !kind.IsRegular() {
				return nativeError(errNativeUnsupported, "%s is not a regular file", d.rel(child))
			}
			info, err := entry.Info()
			if err != nil {
				return nativeError(errNativeUnsafe, "%s changed during discovery", d.rel(child))
			}
			id := strings.ToLower(match[1])
			if other, ok := d.seen[id]; ok {
				return nativeError(errNativeInvalid, "session %s is stored twice, in %s and %s", id, other, d.rel(child))
			}
			d.seen[id] = d.rel(child)
			d.files = append(d.files, nativeFile{path: child, rel: d.rel(child), session: match[1], modified: info.ModTime()})
			continue
		}
		if kind.IsDir() {
			if pattern := d.dirNames[level]; pattern != nil && !pattern.MatchString(entry.Name()) {
				return nativeError(errNativeUnsupported, "%s is not part of the native session layout", d.rel(child))
			}
			if err := d.walk(child, level+1); err != nil {
				return err
			}
			continue
		}
		if match != nil {
			return nativeError(errNativeUnsupported, "%s is outside the native session layout", d.rel(child))
		}
	}
	return nil
}

// list reads one directory that is not a symbolic link, within the entry budget.
func (d *nativeDiscovery) list(path string) ([]fs.DirEntry, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if before.Mode()&os.ModeSymlink != 0 {
		return nil, nativeError(errNativeUnsafe, "%s is a symbolic link", d.rel(path))
	}
	if !before.IsDir() {
		return nil, nativeError(errNativeUnsupported, "%s is not a directory", d.rel(path))
	}
	dir, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	after, err := dir.Stat()
	if err != nil || !os.SameFile(before, after) {
		return nil, nativeError(errNativeUnsafe, "%s changed while opening", d.rel(path))
	}
	var entries []fs.DirEntry
	for {
		batch, err := dir.ReadDir(256)
		d.budget -= len(batch)
		if d.budget < 0 {
			return nil, nativeError(errNativeLimit, "more than %d directory entries", nativeHistoryLimits.Entries)
		}
		entries = append(entries, batch...)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if err := d.ctx.Err(); err != nil {
			return nil, err
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, nil
}

func readNativeTurns(ctx context.Context, file nativeFile, backend string, remaining *int64) ([]NativeTurn, error) {
	before, err := os.Lstat(file.path)
	if err != nil || !before.Mode().IsRegular() {
		return nil, nativeError(errNativeUnsafe, "%s is not a regular file", file.rel)
	}
	f, err := os.Open(file.path)
	if err != nil {
		return nil, nativeError(errNativeUnsafe, "%s cannot be opened", file.rel)
	}
	defer f.Close()
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) {
		return nil, nativeError(errNativeUnsafe, "%s changed while opening", file.rel)
	}
	// The size fixed here is the read snapshot: bytes a writer appends later are
	// never read, and a cut final line is handled as a write in progress.
	size := after.Size()
	start, windowed := int64(0), size > nativeHistoryLimits.Window
	if windowed {
		start = size - nativeHistoryLimits.Window - 1
	}
	cost := size - start
	var head []byte
	if windowed && backend == "codex" {
		// The identity record opens a Codex rollout and is not in the window.
		line, _, err := readNativeLine(bufio.NewReaderSize(io.NewSectionReader(f, 0, size), 64<<10), nativeHistoryLimits.Line)
		if err != nil {
			return nil, nativeError(errNativeLimit, "%s has no readable first line", file.rel)
		}
		head, cost = line, cost+int64(len(line))
	}
	if *remaining -= cost; *remaining < 0 {
		return nil, nativeError(errNativeLimit, "read budget of %d bytes exceeded at %s", nativeHistoryLimits.Total, file.rel)
	}
	reader := bufio.NewReaderSize(io.NewSectionReader(f, start, size-start), 64<<10)
	// Line numbers of a tail window count from the window start.
	label := file.rel
	if windowed {
		label += " (tail window)"
	}
	if windowed {
		if err := skipNativeLine(reader); err != nil {
			return nil, nativeError(errNativeLimit, "%s has a line longer than the %d byte read window", file.rel, nativeHistoryLimits.Window)
		}
	}
	if backend == "claude" {
		state := &claudeHistory{rel: label, session: file.session}
		if err := scanNativeLines(ctx, reader, state.visit); err != nil {
			return nil, err
		}
		return state.finish(), nil
	}
	state := &codexHistory{rel: label, session: file.session, windowed: windowed}
	if head != nil {
		if err := state.visit(head, 1, true); err != nil {
			return nil, err
		}
	}
	if err := scanNativeLines(ctx, reader, state.visit); err != nil {
		return nil, err
	}
	return state.finish()
}

func skipNativeLine(r *bufio.Reader) error {
	for {
		_, err := r.ReadSlice('\n')
		if !errors.Is(err, bufio.ErrBufferFull) {
			return err
		}
	}
}

// readNativeLine returns one line without its terminator. terminated is false
// for a final line the file ends in without a newline.
func readNativeLine(r *bufio.Reader, max int64) (line []byte, terminated bool, err error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if int64(len(buf)+len(chunk)) > max+1 {
			return nil, false, nativeError(errNativeLimit, "a native line is longer than %d bytes", max)
		}
		buf = append(buf, chunk...)
		switch {
		case err == nil:
			return bytes.TrimRight(buf, "\r\n"), true, nil
		case errors.Is(err, bufio.ErrBufferFull):
		case errors.Is(err, io.EOF):
			if len(buf) == 0 {
				return nil, false, io.EOF
			}
			return buf, false, nil
		default:
			return nil, false, err
		}
	}
}

func scanNativeLines(ctx context.Context, r *bufio.Reader, visit func(line []byte, n int, terminated bool) error) error {
	for n := 1; ; n++ {
		if n%256 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		line, terminated, err := readNativeLine(r, nativeHistoryLimits.Line)
		if errors.Is(err, io.EOF) {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if err := visit(line, n, terminated); err != nil {
			return err
		}
	}
}

// decodeNativeLine reports ok=false for a final unterminated line that is not
// yet valid JSON: a writer is still appending it.
func decodeNativeLine(rel string, n int, line []byte, terminated bool, v any) (bool, error) {
	if !terminated && !json.Valid(line) {
		return false, nil
	}
	if err := json.Unmarshal(line, v); err != nil {
		return false, nativeError(errNativeInvalid, "%s line %d is not a valid native record", rel, n)
	}
	return true, nil
}

func parseNativeTime(rel string, n int, value string) (time.Time, error) {
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, nativeError(errNativeInvalid, "%s line %d has no valid timestamp", rel, n)
	}
	return at.UTC(), nil
}

// boundedText accumulates text under a byte cap without unbounded growth. The
// head variant keeps the beginning, the tail variant keeps the end.
type boundedText struct {
	tail bool
	buf  []byte
	cut  bool
}

func (b *boundedText) add(text string) {
	text = strings.TrimSpace(text)
	if text == "" || (!b.tail && b.cut) {
		return
	}
	if len(b.buf) > 0 {
		b.buf = append(b.buf, '\n', '\n')
	}
	b.buf = append(b.buf, text...)
	limit := nativeHistoryLimits.Text
	if b.tail && len(b.buf) > 2*limit {
		b.keepTail(limit)
	} else if !b.tail && len(b.buf) > limit {
		b.keepHead(limit)
	}
}

func (b *boundedText) keepHead(limit int) {
	i := limit
	for i > 0 && !utf8.RuneStart(b.buf[i]) {
		i--
	}
	b.buf, b.cut = b.buf[:i], true
}

func (b *boundedText) keepTail(limit int) {
	i := len(b.buf) - limit
	for i < len(b.buf) && !utf8.RuneStart(b.buf[i]) {
		i++
	}
	b.buf, b.cut = b.buf[i:], true
}

func (b *boundedText) empty() bool { return len(b.buf) == 0 }

func (b *boundedText) String() string {
	limit := nativeHistoryLimits.Text
	if b.tail && len(b.buf) > limit {
		b.keepTail(limit)
	} else if !b.tail && len(b.buf) > limit {
		b.keepHead(limit)
	}
	switch {
	case b.cut && b.tail:
		return "[truncated]\n" + string(b.buf)
	case b.cut:
		return string(b.buf) + "\n[truncated]"
	}
	return string(b.buf)
}

// nativeDraft is a turn under construction. Codex records most messages twice,
// as an event and as a response item; the event is preferred when present.
type nativeDraft struct {
	at                             time.Time
	eventRequest, itemRequest      boundedText
	eventResponse, itemResponse    boundedText
	completed, failed, interrupted bool
}

func newNativeDraft(at time.Time) *nativeDraft {
	return &nativeDraft{at: at, eventResponse: boundedText{tail: true}, itemResponse: boundedText{tail: true}}
}

func (d *nativeDraft) turn(session string) (NativeTurn, bool) {
	request, response := &d.eventRequest, &d.eventResponse
	if request.empty() {
		request = &d.itemRequest
	}
	if response.empty() {
		response = &d.itemResponse
	}
	if request.empty() {
		return NativeTurn{}, false
	}
	status := nativePending
	switch {
	case d.failed:
		status = nativeFailed
	case d.interrupted:
		status = nativeInterrupted
	case d.completed:
		status = nativeCompleted
	}
	return NativeTurn{SessionID: session, At: d.at, Status: status, Request: request.String(), Response: response.String()}, true
}

// Text that harnesses inject into the user role. It is configuration or
// context, not something the user said.
var injectedContext = []string{"<system-reminder>", "<environment_context>", "<user_instructions>", "<local-command-caveat>", "# AGENTS.md instructions for "}

func isInjectedContext(text string) bool {
	text = strings.TrimSpace(text)
	for _, prefix := range injectedContext {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

type claudeHistory struct {
	rel, session string
	cur          *nativeDraft
	turns        []NativeTurn
}

func (c *claudeHistory) visit(line []byte, n int, terminated bool) error {
	var e struct {
		Type      string          `json:"type"`
		Timestamp string          `json:"timestamp"`
		SessionID string          `json:"sessionId"`
		Sidechain bool            `json:"isSidechain"`
		Meta      bool            `json:"isMeta"`
		Compact   bool            `json:"isCompactSummary"`
		APIError  bool            `json:"isApiErrorMessage"`
		Message   json.RawMessage `json:"message"`
	}
	if ok, err := decodeNativeLine(c.rel, n, line, terminated, &e); !ok || err != nil {
		return err
	}
	switch e.Type {
	case "cost-state":
		if c.cur != nil {
			c.cur.completed = true
		}
		return nil
	case "user", "assistant":
	default:
		return nil
	}
	if !strings.EqualFold(e.SessionID, c.session) {
		return nativeError(errNativeInvalid, "%s line %d belongs to another or no session", c.rel, n)
	}
	if e.Sidechain || e.Meta || e.Compact {
		return nil
	}
	var message struct {
		Role       string          `json:"role"`
		Model      string          `json:"model"`
		StopReason string          `json:"stop_reason"`
		Content    json.RawMessage `json:"content"`
	}
	if len(e.Message) == 0 || json.Unmarshal(e.Message, &message) != nil {
		return nativeError(errNativeInvalid, "%s line %d has no valid message", c.rel, n)
	}
	if e.Type == "assistant" {
		if c.cur == nil {
			return nil
		}
		if e.APIError {
			c.cur.failed = true
			return nil
		}
		if message.Model == "<synthetic>" {
			return nil
		}
		text, _ := claudeText(message.Content, "text")
		c.cur.eventResponse.add(text)
		if message.StopReason == "end_turn" || message.StopReason == "stop_sequence" {
			c.cur.completed = true
		}
		return nil
	}
	if message.Role != "" && message.Role != "user" {
		return nil
	}
	text, ok := claudeText(message.Content, "user")
	if !ok || strings.TrimSpace(text) == "" {
		return nil // a tool result or an empty message is not user input
	}
	if marker := strings.TrimSpace(text); marker == "[Request interrupted by user]" || marker == "[Request interrupted by user for tool use]" {
		if c.cur != nil {
			c.cur.interrupted = true
		}
		return nil
	}
	at, err := parseNativeTime(c.rel, n, e.Timestamp)
	if err != nil {
		return err
	}
	c.close()
	c.cur = newNativeDraft(at)
	c.cur.eventRequest.add(text)
	return nil
}

// claudeText joins the text blocks of a message. For a user message ok is false
// when the message carries a tool result; those messages are not user input.
func claudeText(raw json.RawMessage, role string) (string, bool) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if role == "user" && isInjectedContext(text) {
			return "", true
		}
		return text, true
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return "", false
	}
	var parts []string
	for _, block := range blocks {
		if block.Type == "tool_result" {
			return "", false
		}
		if block.Type != "text" || (role == "user" && isInjectedContext(block.Text)) {
			continue
		}
		parts = append(parts, block.Text)
	}
	return strings.Join(parts, "\n"), true
}

func (c *claudeHistory) close() {
	if c.cur == nil {
		return
	}
	if turn, ok := c.cur.turn(c.session); ok {
		c.turns = append(c.turns, turn)
	}
	c.cur = nil
}

func (c *claudeHistory) finish() []NativeTurn {
	c.close()
	return c.turns
}

type codexHistory struct {
	rel, session                  string
	windowed                      bool
	verified, sawTask, sawMessage bool
	cur                           *nativeDraft
	curID                         string
	turns                         []NativeTurn
}

func (c *codexHistory) visit(line []byte, n int, terminated bool) error {
	var e struct {
		Type      string          `json:"type"`
		Timestamp string          `json:"timestamp"`
		Payload   json.RawMessage `json:"payload"`
	}
	if ok, err := decodeNativeLine(c.rel, n, line, terminated, &e); !ok || err != nil {
		return err
	}
	var kind struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(e.Payload, &kind) // a non-object payload has no kind and is ignored
	decode := func(v any) error {
		if json.Unmarshal(e.Payload, v) != nil {
			return nativeError(errNativeInvalid, "%s line %d has an unreadable %s payload", c.rel, n, e.Type)
		}
		return nil
	}
	switch e.Type {
	case "session_meta":
		var meta struct {
			ID string `json:"id"`
		}
		if err := decode(&meta); err != nil {
			return err
		}
		if !strings.EqualFold(meta.ID, c.session) {
			return nativeError(errNativeInvalid, "%s line %d belongs to another session", c.rel, n)
		}
		c.verified = true
	case "event_msg":
		return c.event(kind.Type, e.Timestamp, n, decode)
	case "response_item":
		if kind.Type != "message" || c.cur == nil {
			if kind.Type == "message" {
				c.sawMessage = true
			}
			return nil
		}
		var item struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := decode(&item); err != nil {
			return err
		}
		c.sawMessage = true
		for _, block := range item.Content {
			switch {
			case item.Role == "user" && (block.Type == "" || block.Type == "input_text" || block.Type == "text"):
				if text, ok := codexRequestText(block.Text); ok {
					c.cur.itemRequest.add(text)
				}
			case item.Role == "assistant" && (block.Type == "" || block.Type == "output_text" || block.Type == "text"):
				c.cur.itemResponse.add(block.Text)
			}
		}
	}
	return nil
}

func (c *codexHistory) event(kind, timestamp string, n int, decode func(any) error) error {
	var body struct {
		Message string `json:"message"`
		Turn    string `json:"turn_id"`
	}
	switch kind {
	case "task_started", "user_message", "agent_message", "task_complete", "turn_aborted", "error":
		if err := decode(&body); err != nil {
			return err
		}
	default:
		return nil
	}
	switch kind {
	case "task_started":
		c.sawTask = true
		if c.cur != nil && c.curID == body.Turn {
			return nil
		}
		at, err := parseNativeTime(c.rel, n, timestamp)
		if err != nil {
			return err
		}
		c.close()
		c.cur, c.curID = newNativeDraft(at), body.Turn
	case "user_message":
		c.sawMessage = true
		if c.cur != nil {
			if text, ok := codexRequestText(body.Message); ok {
				c.cur.eventRequest.add(text)
			}
		}
	case "agent_message":
		c.sawMessage = true
		if c.cur != nil {
			c.cur.eventResponse.add(body.Message)
		}
	case "task_complete", "turn_aborted":
		if c.cur == nil || (body.Turn != "" && body.Turn != c.curID) {
			return nil
		}
		if kind == "task_complete" {
			c.cur.completed = true
		} else {
			c.cur.interrupted = true
		}
	case "error":
		if c.cur != nil {
			c.cur.failed = true
		}
	}
	return nil
}

// codexRequestText drops injected context and cuts Offload's own worker
// wrapper, which precedes the task in a delegated exec prompt.
func codexRequestText(text string) (string, bool) {
	text = strings.TrimSpace(text)
	if text == "" || isInjectedContext(text) {
		return "", false
	}
	if strings.HasPrefix(text, "Project instructions from ") || strings.HasPrefix(text, "You are a worker ") {
		const marker = "\nTask:\n"
		if i := strings.LastIndex(text, marker); i >= 0 {
			text = strings.TrimSpace(text[i+len(marker):])
		}
	}
	return text, text != ""
}

func (c *codexHistory) close() {
	if c.cur == nil {
		return
	}
	if turn, ok := c.cur.turn(c.session); ok {
		c.turns = append(c.turns, turn)
	}
	c.cur, c.curID = nil, ""
}

func (c *codexHistory) finish() ([]NativeTurn, error) {
	if (c.sawTask || c.sawMessage) && !c.verified {
		return nil, nativeError(errNativeInvalid, "%s has no session identity record", c.rel)
	}
	if !c.windowed && c.sawMessage && !c.sawTask {
		return nil, nativeError(errNativeUnsupported, "%s has messages but no turn boundaries", c.rel)
	}
	c.close()
	return c.turns, nil
}
