package worker

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
)

func TestGatewayModelsReleaseDateComesOnlyFromRFC3339CreatedAt(t *testing.T) {
	newest := time.Date(2025, 5, 14, 0, 0, 0, 0, time.UTC).Unix()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after_id") == "" {
			fmt.Fprint(w, `{"data":[
				{"id":"dated","display_name":"Dated","created_at":"2025-05-14T00:00:00Z"},
				{"id":"offset","display_name":"Offset","created_at":"2025-05-14T02:00:00+02:00"},
				{"id":"epoch","created_at":"1970-01-01T00:00:00Z"},
				{"id":"before-epoch","created_at":"1969-12-31T23:59:59Z"},
				{"id":"missing"}],"has_more":true,"last_id":"missing"}`)
			return
		}
		fmt.Fprint(w, `{"data":[
			{"id":"invalid","created_at":"yesterday"},
			{"id":"number","created_at":1747180800},
			{"id":"object","created_at":{"date":"2025-05-14T00:00:00Z"}},
			{"id":"null","created_at":null},
			{"id":"bool","created_at":true},
			{"id":"empty","created_at":""}],"has_more":false}`)
	}))
	defer server.Close()
	models, err := gatewayModels(context.Background(), config.Profile{BaseURL: server.URL, Token: "test-credential"})
	if err != nil {
		t.Fatalf("an unusual created_at made the catalog unreadable: %v", err)
	}
	want := map[string]int64{"dated": newest, "offset": newest, "epoch": 0, "before-epoch": 0, "missing": 0,
		"invalid": 0, "number": 0, "object": 0, "null": 0, "bool": 0, "empty": 0}
	if len(models) != len(want) {
		t.Fatalf("catalog changed: %+v", models)
	}
	for _, m := range models {
		if got, ok := want[m.ID]; !ok || m.ReleasedAt != got || m.IsDefault {
			t.Errorf("%s: released_at=%d is_default=%v, want %d and false", m.ID, m.ReleasedAt, m.IsDefault, got)
		}
	}
}

func TestModelChoiceJSONOmitsUnknownMetadataAndReadsOldCatalogs(t *testing.T) {
	data, err := json.Marshal(ModelChoice{ID: "a", Name: "A"})
	if err != nil || string(data) != `{"id":"a","name":"A"}` {
		t.Fatalf("unknown metadata leaked into JSON: %s, %v", data, err)
	}
	var old ModelChoice
	if err := json.Unmarshal([]byte(`{"id":"a","name":"A"}`), &old); err != nil || old.ReleasedAt != 0 || old.IsDefault {
		t.Fatalf("catalog without metadata: %+v, %v", old, err)
	}
	data, _ = json.Marshal(ModelChoice{ID: "a", ReleasedAt: 5, IsDefault: true})
	if !strings.Contains(string(data), `"released_at":5`) || !strings.Contains(string(data), `"is_default":true`) {
		t.Fatalf("metadata missing: %s", data)
	}
}

func TestClaudeModelsMarksOnlyTheExplicitDefault(t *testing.T) {
	frame := `{"type":"control_response","response":{"subtype":"success","request_id":"offload-models","response":{"models":[` +
		`{"value":"default","displayName":"Default (recommended)"},{"value":"opus","displayName":"Opus"}]}}}` + "\n"
	models, err := claudeModels(io.Discard, bufio.NewScanner(strings.NewReader(frame)))
	if err != nil || len(models) != 2 || !models[0].IsDefault || models[1].IsDefault || models[0].ReleasedAt != 0 {
		t.Fatalf("unexpected Claude Code catalog: %+v, %v", models, err)
	}
	frame = strings.ReplaceAll(frame, `"value":"default"`, `"value":"sonnet"`)
	models, err = claudeModels(io.Discard, bufio.NewScanner(strings.NewReader(frame)))
	if err != nil || models[0].IsDefault || models[1].IsDefault {
		t.Fatalf("a default was guessed: %+v, %v", models, err)
	}
}

// serveRPC answers each JSON-RPC request line from reply and ignores notifications.
func serveRPC(t *testing.T, stdin io.Reader, feed func([]byte), reply func(method string) string) {
	t.Helper()
	go func() {
		scan := bufio.NewScanner(stdin)
		for scan.Scan() {
			var req struct {
				ID     json.RawMessage
				Method string
			}
			if json.Unmarshal(scan.Bytes(), &req) != nil || len(req.ID) == 0 {
				continue
			}
			feed([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, reply(req.Method))))
		}
	}()
}

func TestCodexModelsMarksIsDefaultAcrossPages(t *testing.T) {
	reader, writer := io.Pipe()
	defer reader.Close()
	parser := newAppServerParser(writer, Opts{})
	pages := 0
	serveRPC(t, reader, parser.feed, func(method string) string {
		if method != "model/list" {
			return `{}`
		}
		pages++
		if pages == 1 {
			return `{"data":[{"model":"gpt-a","displayName":"A","isDefault":false}],"nextCursor":"next"}`
		}
		return `{"data":[{"model":"gpt-b","displayName":"B","isDefault":true},{"model":"gpt-c","displayName":"C"}]}`
	})
	models, current, err := codexModels(parser)
	if err != nil || current != "gpt-b" || len(models) != 3 ||
		models[0].IsDefault || !models[1].IsDefault || models[2].IsDefault {
		t.Fatalf("unexpected Codex catalog: %+v current=%q err=%v", models, current, err)
	}
	for _, m := range models {
		if m.ReleasedAt != 0 {
			t.Fatalf("Codex release date was inferred: %+v", m)
		}
	}
}

func TestAgyModelsMarksCurrentValueAsDefault(t *testing.T) {
	reader, writer := io.Pipe()
	defer reader.Close()
	acp := newAgyACP(context.Background(), writer)
	serveRPC(t, reader, acp.feed, func(method string) string {
		switch method {
		case "initialize":
			return `{"protocolVersion":1}`
		default:
			return `{"sessionId":"s","configOptions":[{"id":"model","currentValue":"pro","options":[` +
				`{"value":"fast","name":"Fast"},{"name":"Group","options":[{"value":"pro","name":"Pro"},{"value":"max","name":"Max"}]}]}]}`
		}
	})
	models, current, err := agyModels(acp, t.TempDir())
	if err != nil || current != "pro" || len(models) != 3 {
		t.Fatalf("unexpected Antigravity catalog: %+v current=%q err=%v", models, current, err)
	}
	for _, m := range models {
		if m.IsDefault != (m.ID == "pro") || m.ReleasedAt != 0 {
			t.Errorf("%+v", m)
		}
	}
}
