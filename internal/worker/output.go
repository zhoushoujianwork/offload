package worker

import (
	"bytes"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// maxRawKept bounds the raw stdout kept for diagnostics. It only matters when the worker printed
	// no recognizable events, where the raw text is the best error evidence there is.
	maxRawKept = 256 << 10
	// maxLineKept bounds one event line. The final report is a single line, so this is generous;
	// a longer line is dropped rather than buffered without limit.
	maxLineKept = 16 << 20
	// maxCallbackLine bounds the lines handed to onLine; longer ones still feed the parser.
	maxCallbackLine = 256 << 10
)

// lineTap receives the worker's output for transcript capture. It runs under the writer's buffer
// lock, so it must be quick and must not call back into the writer.
type lineTap interface {
	Line([]byte)
	Skipped(reason string, n int)
}

// eventParser folds a worker's newline-delimited events into a streamSummary one line at a time,
// so the full output never has to be kept or re-parsed.
type eventParser interface {
	feed(line []byte)
	summary() streamSummary
}

// parseAll feeds a complete buffer to p. It is the one-shot form of what activityWriter does.
func parseAll(p eventParser, out []byte) streamSummary {
	for _, line := range bytes.Split(out, []byte("\n")) {
		if line = bytes.TrimSpace(line); len(line) > 0 {
			p.feed(line)
		}
	}
	return p.summary()
}

// activityWriter parses the worker's stdout as it arrives and remembers when it last wrote. Memory
// stays bounded however much the worker prints: events are folded into the summary and
// discarded, and only a capped amount of raw text is kept.
type activityWriter struct {
	consumeLine     func([]byte) bool // handles private backend control messages before capture
	strictCallbacks bool
	callbackErr     error
	lineLimit       int
	callbackLimit   int
	callbackTail    bool
	mu              sync.Mutex
	lineMu          sync.Mutex // keeps onLine calls in stream order without holding mu during the callback
	parser          eventParser
	lineFilter      func([]byte) []byte // optional; sanitizes complete lines before every retained or external use
	onLine          func([]byte) error  // optional; sees each complete line of at most maxCallbackLine bytes
	tap             lineTap             // optional; sees every complete line kept, and notes of what was not kept
	lines           [][]byte            // lines completed by the current Write, delivered after mu is released
	pending         []byte              // bytes of the current, unfinished line
	skipping        bool                // inside a line longer than maxLineKept; discard up to its newline
	skippedN        int                 // bytes of that line seen so far
	raw             []byte
	rawCapped       bool
	last            atomic.Int64 // 相对 activityEpoch 的单调时钟纳秒数
}

func newActivityWriter(p eventParser) *activityWriter {
	w := &activityWriter{parser: p, callbackLimit: maxCallbackLine, lineLimit: maxLineKept}
	if _, ok := p.(*appServerParser); ok {
		w.lineFilter = sanitizeCodexAppServerLine
	}
	w.last.Store(time.Since(activityEpoch).Nanoseconds())
	return w
}

func (w *activityWriter) Write(p []byte) (int, error) {
	w.last.Store(time.Since(activityEpoch).Nanoseconds())
	if w.onLine != nil {
		w.lineMu.Lock()
		defer w.lineMu.Unlock()
	}
	w.mu.Lock()
	w.write(p)
	lines := w.lines
	callbackErr := w.callbackErr
	w.lines = nil
	w.mu.Unlock()
	// A callback error is returned to the writer's caller, which stops the worker's output copy.
	for _, line := range lines {
		if err := w.onLine(line); err != nil {
			return len(p), err
		}
	}
	return len(p), callbackErr
}

func (w *activityWriter) write(p []byte) {
	if w.lineFilter == nil && w.consumeLine == nil {
		if room := maxRawKept - len(w.raw); room > 0 {
			w.raw = append(w.raw, p[:min(room, len(p))]...)
		}
		if len(w.raw) >= maxRawKept {
			w.rawCapped = true
		}
	}
	for data := p; len(data) > 0; {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			w.addPending(data)
			break
		}
		w.addPending(data[:i])
		w.endLine(true)
		data = data[i+1:]
	}
}

func (w *activityWriter) addPending(b []byte) {
	if w.skipping {
		w.skippedN += len(b)
		return
	}
	limit := w.lineLimit
	if limit == 0 {
		limit = maxLineKept
	}
	if len(w.pending)+len(b) > limit {
		if w.strictCallbacks {
			w.callbackErr = errors.New("native event exceeds the bounded callback limit")
		}
		w.skippedN = len(w.pending) + len(b)
		w.pending, w.skipping = nil, true
		return
	}
	w.pending = append(w.pending, b...)
}

func (w *activityWriter) endLine(emit bool) {
	if w.skipping {
		if w.tap != nil {
			w.tap.Skipped("line_too_large", w.skippedN)
		}
		if w.lineFilter != nil {
			w.deliverLine(imageOmissionFrame("line_too_large", w.skippedN), emit)
		}
	}
	if !w.skipping {
		if line := bytes.TrimSpace(w.pending); len(line) > 0 {
			if w.lineFilter != nil {
				line = w.lineFilter(line)
			}
			w.deliverLine(line, emit)
		}
	}
	w.skipping, w.skippedN = false, 0
	if cap(w.pending) > 1<<20 {
		w.pending = nil
	} else {
		w.pending = w.pending[:0]
	}
}

func (w *activityWriter) deliverLine(line []byte, emit bool) {
	if w.consumeLine != nil && w.consumeLine(line) {
		return
	}
	if w.lineFilter != nil || w.consumeLine != nil {
		w.appendRawLine(line, emit)
	}
	if w.parser != nil {
		w.parser.feed(line)
	}
	if w.tap != nil {
		if emit || json.Valid(line) {
			w.tap.Line(line)
		} else {
			w.tap.Skipped("unterminated_final_line", len(line))
		}
	}
	limit := w.callbackLimit
	if limit == 0 {
		limit = maxCallbackLine
	}
	if emit && w.onLine != nil && len(line) <= limit {
		w.lines = append(w.lines, bytes.Clone(line))
	}
}

func (w *activityWriter) appendRawLine(line []byte, newline bool) {
	wanted := len(line)
	if newline {
		wanted++
	}
	room := maxRawKept - len(w.raw)
	if wanted > room {
		w.rawCapped = true
	}
	if room > 0 {
		kept := min(room, len(line))
		w.raw = append(w.raw, line[:kept]...)
		room -= kept
		if kept == len(line) && newline && room > 0 {
			w.raw = append(w.raw, '\n')
			room--
		}
	}
}

// finish parses a final line that had no trailing newline. Call it once the worker has exited.
func (w *activityWriter) finish() error {
	w.lineMu.Lock()
	defer w.lineMu.Unlock()
	w.mu.Lock()
	if len(w.pending) > 0 || w.lineFilter != nil && w.skipping {
		w.endLine(w.callbackTail)
	}
	lines := w.lines
	w.lines = nil
	w.mu.Unlock()
	for _, line := range lines {
		if err := w.onLine(line); err != nil {
			return err
		}
	}
	return nil
}

func (w *activityWriter) summary() streamSummary {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.parser == nil {
		return streamSummary{}
	}
	return w.parser.summary()
}

// Bytes returns a copy of the raw stdout kept so far, capped at maxRawKept.
func (w *activityWriter) Bytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return bytes.Clone(w.raw)
}

// String is the raw stdout kept for diagnostics, capped at maxRawKept.
func (w *activityWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.rawCapped {
		return string(w.raw) + "\n[output truncated]"
	}
	return string(w.raw)
}
