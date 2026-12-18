package runcontrol

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhoushoujianwork/offload/internal/history"
)

func TestStopIsAuthenticatedAndIsolated(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	a, cancelA := context.WithCancel(context.Background())
	defer cancelA()
	b, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	first, err := Register(Info{RunID: strings.Repeat("a", 32)}, cancelA)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Finish(history.Record{Status: "error"})
	second, err := Register(Info{RunID: strings.Repeat("b", 32)}, cancelB)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Finish(history.Record{Status: "ok"})
	m, _ := Read(first.m.RunID)
	response, err := http.Post("http://"+m.Address+"/stop", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 403 || a.Err() != nil {
		t.Fatal("unauthenticated stop accepted")
	}
	if err := Stop(t.Context(), first.m.RunID); err != nil {
		t.Fatal(err)
	}
	if a.Err() != context.Canceled || b.Err() != nil {
		t.Fatal("stop crossed execution boundaries")
	}
	m, _ = Read(first.m.RunID)
	if m.Phase != "stopping" || !m.Active() {
		t.Fatal(m.Phase)
	}
	first.Finish(history.Record{Status: "error", ErrorKind: "canceled", Session: "native"})
	m, _ = Read(first.m.RunID)
	if m.Active() || m.Status != "canceled" || m.Session != "native" {
		t.Fatal(m)
	}
	if err := Stop(t.Context(), first.m.RunID); err == nil {
		t.Fatal("terminal run accepted stop")
	}
}

func TestResumeLeaseAndLineage(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	id, next := strings.Repeat("c", 32), strings.Repeat("d", 32)
	r, err := Register(Info{RunID: id}, func() {})
	if err != nil {
		t.Fatal(err)
	}
	r.Finish(history.Record{Status: "error", ErrorKind: "canceled", Session: "native"})
	release, err := Lease(id)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := Lease(id); err == nil {
		other()
		t.Fatal("duplicate lease accepted")
	}
	if err := MarkResuming(id, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	release()
	child, err := Register(Info{RunID: next, ResumedFrom: id}, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer child.Finish(history.Record{Status: "ok"})
	m, _ := Read(id)
	if m.ResumedBy != next || m.Status != "canceled" {
		t.Fatal(m)
	}
	if err := SetResumedBy(id, strings.Repeat("e", 32)); err == nil {
		t.Fatal("second resume accepted")
	}
}

func TestRejectUnsafeControlStorageAndResume(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	id := strings.Repeat("f", 32)
	if err := Validate(Info{RunID: id, ResumeCommand: []string{"sh", "-c", "echo bad"}, ResumeDirectory: t.TempDir()}); err == nil {
		t.Fatal("relative entry point accepted")
	}
	if err := os.MkdirAll(filepath.Dir(Dir()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), Dir()); err != nil {
		t.Fatal(err)
	}
	if _, err := Register(Info{RunID: id}, func() {}); err == nil {
		t.Fatal("symlink storage accepted")
	}
}

func TestDeadResumeReservationDoesNotBlockExplicitContinuation(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	id, next := strings.Repeat("1", 32), strings.Repeat("2", 32)
	r, err := Register(Info{RunID: id}, func() {})
	if err != nil {
		t.Fatal(err)
	}
	r.Finish(history.Record{Status: "error", ErrorKind: "canceled", Session: "native"})
	r.m.ResumePID = os.Getpid()
	r.m.ResumePIDStart = "stale-process-identity"
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	child, err := Register(Info{RunID: next, ResumedFrom: id}, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer child.Finish(history.Record{Status: "ok"})
	source, _ := Read(id)
	if source.ResumedBy != next {
		t.Fatal("explicit continuation did not replace a dead reservation")
	}
}

func TestUpdateRoutePersistsAtomicallyAndKeepsStop(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	id := strings.Repeat("e", 32)
	r, err := Register(Info{RunID: id, Caller: "agh", Profile: "first", Backend: "claude", Model: "raw-a", ProfileFingerprint: "fp1", Directory: "/work"}, cancel)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.UpdateRoute(Route{Profile: "second", Backend: "codex", Model: "raw-b", ProfileFingerprint: "fp2", ModelRouteID: "codex:raw-b", ModelProviderID: "codex:acct"}); err != nil {
		t.Fatal(err)
	}
	m, err := Read(id)
	if err != nil {
		t.Fatal(err)
	}
	if m.Profile != "second" || m.Backend != "codex" || m.Model != "raw-b" || m.ProfileFingerprint != "fp2" || m.ModelRouteID != "codex:raw-b" || m.ModelProviderID != "codex:acct" {
		t.Fatalf("route not persisted: %+v", m.Info)
	}
	if m.Caller != "agh" || m.Directory != "/work" || m.Phase != "running" || !m.Active() {
		t.Fatalf("identity or phase changed: %+v", m)
	}
	if err := Stop(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if err := r.UpdateRoute(Route{Profile: "third", Backend: "claude", Model: "raw-c", ProfileFingerprint: "fp3"}); err != nil {
		t.Fatal(err)
	}
	if m, _ = Read(id); m.Phase != "stopping" || m.Profile != "third" || m.ModelRouteID != "" {
		t.Fatalf("stop request lost or stale route fields kept: %+v", m)
	}
	r.Finish(history.Record{Status: "error", ErrorKind: "canceled"})
	if err := r.UpdateRoute(Route{Profile: "late"}); err == nil {
		t.Fatal("finished registration accepted a route update")
	}
	if m, _ = Read(id); m.Profile != "third" || m.Phase != "done" {
		t.Fatalf("late update changed a finished manifest: %+v", m)
	}
}
