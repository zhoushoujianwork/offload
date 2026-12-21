//go:build darwin || linux

package managedmodel

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const testKey = "synthetic-model-key-1234"

var validRequest = Request{
	Account: "testing",
	Message: json.RawMessage(`{"model":"claude-example","max_tokens":12,"messages":[{"role":"user","content":"test"}]}`),
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testServer(roundTrip roundTripFunc) server {
	return server{
		callerUID: uint32(os.Geteuid()),
		accounts: map[string]*accountState{"testing": {
			key: testKey,
			policy: account{
				Models:            []string{"claude-example"},
				MaxOutputTokens:   20,
				RequestsPerMinute: 16,
			},
		}},
		client: &http.Client{Transport: roundTrip},
	}
}

func upstreamResponse(code int, text string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(text))}
}

func TestPolicyAndCredentialHandling(t *testing.T) {
	var calls int
	s := testServer(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodPost || r.URL.String() != endpoint || r.Header.Get("X-Api-Key") != testKey {
			t.Fatal("request was not sent only to the official endpoint with the expected credential")
		}
		if r.Header.Get("Anthropic-Version") == "" {
			t.Fatal("provider version header missing")
		}
		switch calls {
		case 1:
			return upstreamResponse(200, `{"content":[{"type":"text","text":"ok"}]}`), nil
		case 2:
			return upstreamResponse(403, `{"error":"`+testKey+`"}`), nil
		default:
			return upstreamResponse(200, `{"text":"`+testKey+`"}`), nil
		}
	})
	for _, request := range []Request{
		{Account: "unknown", Message: validRequest.Message},
		{Account: "testing", Message: json.RawMessage(`{"model":"claude-other","max_tokens":1,"messages":[{}]}`)},
		{Account: "testing", Message: json.RawMessage(`{"model":"claude-example","max_tokens":21,"messages":[{}]}`)},
		{Account: "testing", Message: json.RawMessage(`{"model":"claude-example","max_tokens":1,"messages":[{}],"mcp_servers":[]}`)},
		{Account: "testing", Message: json.RawMessage(`{"model":"claude-example","max_tokens":1,"messages":[{}],"tools":[{"type":"web_search_20250305","name":"search"}]}`)},
	} {
		if result := s.invoke(context.Background(), request); result.Error == "" {
			t.Fatalf("unexpected permitted request: %s", request.Message)
		}
	}
	if calls != 0 {
		t.Fatal("a denied request reached the provider")
	}
	if got := s.invoke(context.Background(), validRequest); len(got.Message) == 0 || got.Error != "" {
		t.Fatalf("expected a model response: %+v", got)
	}
	for i := 0; i < 2; i++ {
		got := s.invoke(context.Background(), validRequest)
		data, err := json.Marshal(got)
		if err != nil || got.Error == "" || strings.Contains(string(data), testKey) {
			t.Fatal("expected a sanitized provider error")
		}
	}
}

func TestUnixIPCAuthenticatesAndSupportsConcurrentCalls(t *testing.T) {
	uid := uint32(os.Geteuid())
	if uid == 0 {
		t.Skip("client rejects root service identities")
	}
	// This test runs both components as the development user. Serve separately
	// requires a dedicated identity and checks the protected files.
	socket := shortSocket(t)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var calls atomic.Int32
	s := testServer(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.Header.Get("X-Api-Key") != testKey {
			t.Error("missing synthetic auth")
		}
		return upstreamResponse(200, `{"stop_reason":"end_turn","content":[]}`), nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.serve(ctx, listener) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	if _, err := Call(ctx, socket, uid+1, validRequest); err == nil {
		t.Fatal("mismatched service identity accepted")
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := Call(ctx, socket, uid, validRequest)
			if err != nil || !json.Valid(got) || strings.Contains(string(got), testKey) {
				t.Errorf("IPC call failed: %v", err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 4 {
		t.Fatalf("wanted only four approved calls, got %d", calls.Load())
	}
}

func TestUnixIPCRejectsPeerBeforeReadingRequest(t *testing.T) {
	uid := uint32(os.Geteuid())
	if uid == 0 {
		t.Skip("client rejects root service identities")
	}
	socket := shortSocket(t)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	s := testServer(func(*http.Request) (*http.Response, error) {
		t.Error("unauthorized peer reached provider")
		return upstreamResponse(500, ""), nil
	})
	s.callerUID = uid + 1
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.serve(ctx, listener) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	if _, err := Call(ctx, socket, uid, validRequest); err == nil {
		t.Fatal("unauthorized peer accepted")
	}
}

func shortSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "offload-model-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "model.sock")
}
