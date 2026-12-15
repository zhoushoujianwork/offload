package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/history"
	"github.com/zhoushoujianwork/offload/internal/worker"
)

func decodeCandidatesJSON(t *testing.T, raw string) []profileEntry {
	t.Helper()
	var doc struct {
		Caller     string         `json:"caller"`
		Mapped     bool           `json:"mapped"`
		Candidates []profileEntry `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("decode candidates: %v: %s", err, raw)
	}
	return doc.Candidates
}

func findProfileEntry(t *testing.T, entries []profileEntry, name string) profileEntry {
	t.Helper()
	for _, e := range entries {
		if e.Name == name {
			return e
		}
	}
	t.Fatalf("profile %q not found in %+v", name, entries)
	return profileEntry{}
}

func TestGatewayStatusNormalRunSuccessOverridesAndUnavailableClear(t *testing.T) {
	work, _ := setup(t, okReply)
	cfgPath := config.Path()

	// Fresh third-party Claude gateway has no last_success_at (unknown) and stays available.
	code, out, errb := runCLI("profiles", "--json")
	if code != 0 || errb != "" {
		t.Fatalf("profiles --json: code=%d err=%s", code, errb)
	}
	if strings.Contains(out, `"last_success_at"`) {
		t.Fatalf("fresh gateway must omit last_success_at: %s", out)
	}
	entry := findProfileEntry(t, decodeSnap(t, out).Profiles, "cheap")
	if !entry.Available || entry.Disabled || entry.LastSuccessAt != "" {
		t.Fatalf("fresh entry = %+v", entry)
	}

	// Per-run model override differing from saved profile must skip evidence and not clear unavailable.
	if err := config.SetUnavailable(cfgPath, "cheap", "model not available: missing", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if code, _, errb := runCLI("-p", "cheap", "-m", "other-model", "-d", work, "check override"); code != 0 {
		t.Fatalf("override run failed: code=%d err=%s", code, errb)
	}
	if _, err := os.Stat(gatewayStatusPath(cfgPath, "cheap")); !os.IsNotExist(err) {
		t.Fatalf("differing -m override must not write sidecar: err=%v", err)
	}
	cfgAfterOverride, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfgAfterOverride.Profiles["cheap"].Unavailable == nil {
		t.Fatal("differing -m override must not clear unavailable state")
	}

	// Normal CLI run on the unchanged unavailable gateway clears unavailable and writes 0600 sidecar.
	if code, _, errb := runCLI("-p", "cheap", "-d", work, "confirmed run"); code != 0 {
		t.Fatalf("confirmed run failed: code=%d err=%s", code, errb)
	}
	sidecar := gatewayStatusPath(cfgPath, "cheap")
	st, err := os.Stat(sidecar)
	if err != nil {
		t.Fatalf("expected sidecar at %s: %v", sidecar, err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("sidecar mode = %o, want 0600", st.Mode().Perm())
	}
	if dirSt, err := os.Stat(filepath.Dir(sidecar)); err != nil || dirSt.Mode().Perm() != 0o700 {
		t.Fatalf("sidecar dir mode = %v err=%v, want 0700", dirSt, err)
	}

	// Exposed on both profiles --json and caller candidates.
	if code, _, errb := runCLI("default", "--caller", "codex", "cheap"); code != 0 {
		t.Fatalf("set caller default: code=%d err=%s", code, errb)
	}
	code, profOut, errb := runCLI("profiles", "--json")
	if code != 0 || errb != "" {
		t.Fatalf("profiles --json: code=%d err=%s", code, errb)
	}
	entry = findProfileEntry(t, decodeSnap(t, profOut).Profiles, "cheap")
	if !entry.Available || entry.UnavailableAt != "" || entry.UnavailableReason != "" {
		t.Fatalf("expected unavailable cleared: %+v", entry)
	}
	if _, err := time.Parse(time.RFC3339, entry.LastSuccessAt); err != nil {
		t.Fatalf("invalid last_success_at %q: %v", entry.LastSuccessAt, err)
	}
	code, candOut, errb := runCLI("default", "--caller", "codex", "--json")
	if code != 0 || errb != "" {
		t.Fatalf("default --caller --json: code=%d err=%s", code, errb)
	}
	cand := findProfileEntry(t, decodeCandidatesJSON(t, candOut), "cheap")
	if cand.LastSuccessAt != entry.LastSuccessAt {
		t.Fatalf("candidate last_success_at=%q want %q", cand.LastSuccessAt, entry.LastSuccessAt)
	}

	// Healthy gateway success must NOT rewrite config.json.
	past := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(cfgPath, past, past); err != nil {
		t.Fatal(err)
	}
	if code, _, errb := runCLI("-p", "cheap", "-d", work, "healthy run"); code != 0 {
		t.Fatalf("healthy run failed: code=%d err=%s", code, errb)
	}
	cfgSt, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfgSt.ModTime().Equal(past) {
		t.Fatalf("config.json was rewritten on healthy run: modtime=%v want %v", cfgSt.ModTime(), past)
	}
}

func TestGatewayStatusMissingCorruptDisabledAndOtherBackends(t *testing.T) {
	t.Run("permanent_failure_no_sidecar", func(t *testing.T) {
		work, _ := setup(t, `{"type":"result","is_error":true,"result":"HTTP 401 Unauthorized"}`)
		cfgPath := config.Path()
		if code, _, _ := runCLI("-p", "cheap", "-d", work, "fail"); code == 0 {
			t.Fatal("expected failure")
		}
		if _, err := os.Stat(gatewayStatusPath(cfgPath, "cheap")); !os.IsNotExist(err) {
			t.Fatalf("failed run must not write sidecar: err=%v", err)
		}
		code, out, errb := runCLI("profiles", "--json")
		if code != 0 || errb != "" {
			t.Fatalf("profiles --json: code=%d err=%s", code, errb)
		}
		u := findProfileEntry(t, decodeSnap(t, out).Profiles, "cheap")
		if u.Available || u.UnavailableReason == "" || u.LastSuccessAt != "" {
			t.Fatalf("failed gateway should be unavailable without last_success_at: %+v", u)
		}
	})

	work, _ := setup(t, okReply)
	cfgPath := config.Path()
	rawCfg := `{
		"default":"gw-unknown",
		"profiles":{
			"gw-unknown":{"base_url":"https://gw1.example","model":"m-1","token_cmd":"echo tok1"},
			"gw-disabled":{"disabled":true,"base_url":"https://gw2.example","model":"m-1","token_cmd":"echo tok2"},
			"gw-badsidecar":{"base_url":"https://gw3.example","model":"m-1","token_cmd":"echo tok3"},
			"claude-native":{"backend":"claude","auth_mode":"native","model":"sonnet"},
			"cx":{"backend":"codex","model":"gpt-5"},
			"ag":{"backend":"agy","model":"gemini"}
		}
	}`
	if err := os.WriteFile(cfgPath, []byte(rawCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	// Corrupt and mismatched-profile sidecars are safely ignored.
	badPath := gatewayStatusPath(cfgPath, "gw-badsidecar")
	if err := os.MkdirAll(filepath.Dir(badPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badPath, []byte(`{"profile":"other","profile_fingerprint":"abc","last_success_at":"not-a-time"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Native Claude run must NOT write a gateway sidecar or expose last_success_at.
	if code, _, errb := runCLI("-p", "claude-native", "-d", work, "native ok"); code != 0 {
		t.Fatalf("native run failed: code=%d err=%s", code, errb)
	}
	if _, err := os.Stat(gatewayStatusPath(cfgPath, "claude-native")); !os.IsNotExist(err) {
		t.Fatalf("native claude must not write gateway sidecar: err=%v", err)
	}

	// Even if a sidecar file were planted for a non-gateway profile, snapshot must ignore it.
	cfg, _ := config.Load(cfgPath)
	for _, name := range []string{"claude-native", "cx", "ag"} {
		_ = writeGatewaySuccess(cfgPath, name, profileFingerprint(name, cfg.Profiles[name]), time.Now())
	}

	code, out, errb := runCLI("profiles", "--json")
	if code != 0 || errb != "" {
		t.Fatalf("profiles --json: code=%d err=%s", code, errb)
	}
	snap := decodeSnap(t, out)
	u := findProfileEntry(t, snap.Profiles, "gw-unknown")
	if !u.Available || u.Disabled || u.LastSuccessAt != "" {
		t.Fatalf("fresh gateway should be available and unknown: %+v", u)
	}
	d := findProfileEntry(t, snap.Profiles, "gw-disabled")
	if !d.Disabled || d.Available || d.LastSuccessAt != "" {
		t.Fatalf("disabled semantics broken: %+v", d)
	}
	b := findProfileEntry(t, snap.Profiles, "gw-badsidecar")
	if !b.Available || b.LastSuccessAt != "" {
		t.Fatalf("corrupt sidecar should yield unknown: %+v", b)
	}
	for _, name := range []string{"claude-native", "cx", "ag"} {
		e := findProfileEntry(t, snap.Profiles, name)
		if e.LastSuccessAt != "" {
			t.Fatalf("non-gateway %s leaked last_success_at=%q", name, e.LastSuccessAt)
		}
	}
}

func TestGatewayStatusChangedConfigInvalidatesEvidenceAndMidFlightChange(t *testing.T) {
	work, _ := setup(t, okReply)
	cfgPath := config.Path()

	if code, _, errb := runCLI("-p", "cheap", "-d", work, "initial ok"); code != 0 {
		t.Fatalf("initial run failed: code=%d err=%s", code, errb)
	}
	snap, err := buildProfileSnapshot(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := findProfileEntry(t, snap.Profiles, "cheap").LastSuccessAt; got == "" {
		t.Fatal("expected last_success_at after initial success")
	}

	// Changing model, base_url, token_cmd or endpoint changes fingerprint -> evidence becomes unknown.
	for _, patch := range []string{
		`{"name":"cheap","model":"m-2"}`,
		`{"name":"cheap","base_url":"https://gw2.example/anthropic"}`,
		`{"name":"cheap","auth_mode":"token","secret":"new-secret-value"}`,
		`{"name":"cheap","endpoint":"llm"}`,
	} {
		// Re-seed verified evidence for current config before each mutation.
		cfgCur, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeGatewaySuccess(cfgPath, "cheap", profileFingerprint("cheap", cfgCur.Profiles["cheap"]), time.Now()); err != nil {
			t.Fatal(err)
		}
		code, out, errb := runProfileCLI([]string{"profile", "save", "--json"}, patch)
		if code != 0 || errb != "" {
			t.Fatalf("save %s failed: code=%d err=%s", patch, code, errb)
		}
		if got := findProfileEntry(t, decodeSnap(t, out).Profiles, "cheap").LastSuccessAt; got != "" {
			t.Fatalf("patch %s did not invalidate last_success_at=%q", patch, got)
		}
	}

	// Mid-flight config change during retest must not record stale evidence or clear unavailable.
	if err := config.SetUnavailable(cfgPath, "cheap", "authentication failed: old", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	oldProbe := probeProfile
	t.Cleanup(func() { probeProfile = oldProbe })
	probeProfile = func(_ context.Context, p, _ string) probeOutcome {
		// Mutate profile while probe is in flight.
		loaded, err := config.Load(p)
		if err != nil {
			t.Fatal(err)
		}
		prof := loaded.Profiles["cheap"]
		prof.Model = "m-changed-midflight"
		if err := config.SaveProfile(p, "cheap", prof, false); err != nil {
			t.Fatal(err)
		}
		return probeOutcome{OK: true}
	}
	if _, err := retestProfile(context.Background(), cfgPath, "cheap"); err != nil {
		t.Fatalf("retestProfile: %v", err)
	}
	snap, err = buildProfileSnapshot(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	e := findProfileEntry(t, snap.Profiles, "cheap")
	if e.Available || e.LastSuccessAt != "" {
		t.Fatalf("mid-flight changed gateway must remain unavailable and unverified: %+v", e)
	}

	// Mid-flight config change during a normal CLI run must also neither record stale evidence nor clear unavailable.
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	staleProf := loaded.Profiles["cheap"]
	staleProf.Model = "m-before-edit"
	recordRunSuccess(cfgPath, worker.Opts{ProfileName: "cheap", Profile: staleProf, Model: staleProf.Model}, time.Now())
	snap, err = buildProfileSnapshot(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	e = findProfileEntry(t, snap.Profiles, "cheap")
	if e.Available || e.LastSuccessAt != "" {
		t.Fatalf("mid-flight changed normal run must remain unavailable and unverified: %+v", e)
	}
}

func TestGatewayStatusRedaction(t *testing.T) {
	path := profileCfg(t, `{"default":"gw","profiles":{
		"gw":{"base_url":"`+pjPrivate+`","model":"m1","token":"`+pjToken+`"},
		"gwcmd":{"base_url":"https://gw.example/v1","model":"m2","token_cmd":"`+pjCmd+`"}
	}}`)
	stubProbe(t, probeOutcome{OK: true})
	var out, errb bytes.Buffer
	for _, name := range []string{"gw", "gwcmd"} {
		if code := cmdProfileTest([]string{name}, &out, &errb); code != 0 {
			t.Fatalf("retest %s: code=%d err=%s", name, code, errb.String())
		}
		sidecar := gatewayStatusPath(path, name)
		st, err := os.Stat(sidecar)
		if err != nil {
			t.Fatalf("stat sidecar %s: %v", name, err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("sidecar %s mode=%o want 0600", name, st.Mode().Perm())
		}
		raw, err := os.ReadFile(sidecar)
		if err != nil {
			t.Fatal(err)
		}
		noLeak(t, string(raw))
		if strings.Contains(string(raw), "gw.example") {
			t.Fatalf("sidecar should not store base_url: %s", raw)
		}
	}
	if code, _, errb := runCLI("default", "--caller", "codex", "--pool", "gw", "gwcmd"); code != 0 {
		t.Fatalf("set pool: code=%d err=%s", code, errb)
	}
	_, profJSON, _ := runCLI("profiles", "--json")
	_, candJSON, _ := runCLI("default", "--caller", "codex", "--json")
	noLeak(t, profJSON, candJSON)
	for _, bad := range []string{"profile_fingerprint", "gw.example.com/v1?key="} {
		if strings.Contains(profJSON, bad) || strings.Contains(candJSON, bad) {
			t.Fatalf("unexpected field %q in JSON output", bad)
		}
	}
}

func TestGatewayStatusManualRetest(t *testing.T) {
	path := setupRetest(t)
	if err := config.SetUnavailable(path, "a", "authentication failed: bad key", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	// Failed retest does not write evidence.
	stubProbe(t, probeOutcome{ErrorKind: "rate_limit", Message: "429 too many requests"})
	var out, errb bytes.Buffer
	if code := cmdProfileTest([]string{"a"}, &out, &errb); code != 1 {
		t.Fatalf("code=%d", code)
	}
	if _, err := os.Stat(gatewayStatusPath(path, "a")); !os.IsNotExist(err) {
		t.Fatalf("failed retest must not write sidecar: err=%v", err)
	}

	// Successful retest clears unavailable and writes last_success_at.
	stubProbe(t, probeOutcome{OK: true})
	out.Reset()
	errb.Reset()
	if code := cmdProfileTest([]string{"a"}, &out, &errb); code != 0 {
		t.Fatalf("code=%d out=%s err=%s", code, out.String(), errb.String())
	}
	snap, err := buildProfileSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	a := findProfileEntry(t, snap.Profiles, "a")
	if !a.Available || a.UnavailableAt != "" || a.LastSuccessAt == "" {
		t.Fatalf("after successful retest: %+v", a)
	}

	// Healthy retest does NOT rewrite config.json.
	past := time.Date(2020, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
	if code := cmdProfileTest([]string{"a"}, &out, &errb); code != 0 {
		t.Fatalf("healthy retest failed: code=%d", code)
	}
	if st, err := os.Stat(path); err != nil || !st.ModTime().Equal(past) {
		t.Fatalf("healthy retest rewrote config.json: st=%v err=%v", st, err)
	}

	// Canceled retest on b must not write sidecar.
	ctx, cancel := context.WithCancel(context.Background())
	old := probeProfile
	t.Cleanup(func() { probeProfile = old })
	probeProfile = func(context.Context, string, string) probeOutcome {
		cancel()
		return probeOutcome{OK: true}
	}
	if _, err := retestProfile(ctx, path, "b"); err != nil {
		t.Fatalf("canceled retest err=%v", err)
	}
	if _, err := os.Stat(gatewayStatusPath(path, "b")); !os.IsNotExist(err) {
		t.Fatalf("canceled retest must not write sidecar: err=%v", err)
	}
}

func TestGatewayStatusMultiCandidateRouting(t *testing.T) {
	work, _ := setup(t, okReply)
	cfgPath := config.Path()
	rawCfg := `{
		"default":"gw-unv-1",
		"profiles":{
			"gw-unv-1":{"base_url":"https://u1.example","model":"m-1","token_cmd":"echo u1"},
			"gw-unv-2":{"base_url":"https://u2.example","model":"m-1","token_cmd":"echo u2"},
			"gw-ver-1":{"base_url":"https://v1.example","model":"m-1","token_cmd":"echo v1"},
			"gw-ver-2":{"base_url":"https://v2.example","model":"m-1","token_cmd":"echo v2"},
			"claude-native":{"backend":"claude","auth_mode":"native","model":"sonnet"},
			"cx":{"backend":"codex","model":"gpt-5"}
		}
	}`
	if err := os.WriteFile(cfgPath, []byte(rawCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, verified := range []string{"gw-ver-1", "gw-ver-2"} {
		if err := writeGatewaySuccess(cfgPath, verified, profileFingerprint(verified, cfg.Profiles[verified]), time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	// Stable ordering in candidateRoute.next: verified & other available candidates first,
	// unverified gateways kept eligible after them in their original relative order.
	cfg.CallerDefaults = map[string]string{"codex": "gw-unv-1"}
	cfg.CallerFallbacks = map[string][]string{"codex": {"gw-unv-2", "gw-ver-1", "claude-native", "cx", "gw-ver-2"}}

	var route candidateRoute
	var got []string
	for i := 0; i < 6; i++ {
		name, err := route.next(context.Background(), cfg, "codex", "")
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		got = append(got, name)
	}
	want := []string{"gw-ver-1", "claude-native", "cx", "gw-ver-2", "gw-unv-1", "gw-unv-2"}
	if !slices.Equal(got, want) {
		t.Fatalf("route order = %v, want %v", got, want)
	}

	// Explicit --prefer keeps exact preferred-first ordering (even for an unverified gateway).
	var prefRoute candidateRoute
	var prefGot []string
	for i := 0; i < 6; i++ {
		name, err := prefRoute.next(context.Background(), cfg, "codex", "gw-unv-2")
		if err != nil {
			t.Fatalf("prefer step %d: %v", i, err)
		}
		prefGot = append(prefGot, name)
	}
	prefWant := []string{"gw-unv-2", "gw-unv-1", "gw-ver-1", "claude-native", "cx", "gw-ver-2"}
	if !slices.Equal(prefGot, prefWant) {
		t.Fatalf("prefer order = %v, want %v", prefGot, prefWant)
	}

	// All-unverified pool keeps unverified gateways eligible in original order.
	cfg.CallerDefaults = map[string]string{"codex": "gw-unv-1"}
	cfg.CallerFallbacks = map[string][]string{"codex": {"gw-unv-2"}}
	var unvRoute candidateRoute
	first, err := unvRoute.next(context.Background(), cfg, "codex", "")
	second, err2 := unvRoute.next(context.Background(), cfg, "codex", "")
	if err != nil || err2 != nil || first != "gw-unv-1" || second != "gw-unv-2" {
		t.Fatalf("all-unverified route = (%q,%v), (%q,%v)", first, err, second, err2)
	}

	// End-to-end CLI routing: pool [gw-unv-1, gw-ver-1] chooses gw-ver-1 without --prefer,
	// chooses gw-unv-1 with --prefer, with -p, with OFFLOAD_PROFILE, and on -r resume.
	if code, _, errb := runCLI("default", "--caller", "codex", "--pool", "gw-unv-1", "gw-ver-1"); code != 0 {
		t.Fatalf("set pool: code=%d err=%s", code, errb)
	}
	runPick := func(extra ...string) history.Record {
		t.Helper()
		args := append([]string{"--caller", "codex", "-json", "-d", work}, extra...)
		code, out, errb := runCLI(append(args, "route check")...)
		var rec history.Record
		if code != 0 || json.Unmarshal([]byte(out), &rec) != nil {
			t.Fatalf("run %v: code=%d out=%s err=%s", extra, code, out, errb)
		}
		return rec
	}
	if rec := runPick(); rec.Profile != "gw-ver-1" {
		t.Fatalf("multi-candidate without prefer picked %q, want gw-ver-1", rec.Profile)
	}
	if rec := runPick("--prefer", "gw-unv-1"); rec.Profile != "gw-unv-1" {
		t.Fatalf("--prefer picked %q, want gw-unv-1", rec.Profile)
	}
	// Reset gw-unv-1 sidecar so it is unverified again for pin / env / single-default / resume checks.
	_ = os.Remove(gatewayStatusPath(cfgPath, "gw-unv-1"))
	pinRec := runPick("-p", "gw-unv-1")
	if pinRec.Profile != "gw-unv-1" {
		t.Fatalf("-p picked %q, want gw-unv-1", pinRec.Profile)
	}
	_ = os.Remove(gatewayStatusPath(cfgPath, "gw-unv-1"))
	if resRec := runPick("-r", pinRec.Session); resRec.Profile != "gw-unv-1" {
		t.Fatalf("-r resume picked %q, want gw-unv-1", resRec.Profile)
	}
	_ = os.Remove(gatewayStatusPath(cfgPath, "gw-unv-1"))
	t.Setenv("OFFLOAD_PROFILE", "gw-unv-1")
	if envRec := runPick(); envRec.Profile != "gw-unv-1" {
		t.Fatalf("OFFLOAD_PROFILE picked %q, want gw-unv-1", envRec.Profile)
	}
	t.Setenv("OFFLOAD_PROFILE", "")

	// Single caller default preserves exact behavior for an unverified gateway.
	_ = os.Remove(gatewayStatusPath(cfgPath, "gw-unv-1"))
	if code, _, errb := runCLI("default", "--caller", "codex", "gw-unv-1"); code != 0 {
		t.Fatalf("single default: code=%d err=%s", code, errb)
	}
	if singleRec := runPick(); singleRec.Profile != "gw-unv-1" {
		t.Fatalf("single default picked %q, want gw-unv-1", singleRec.Profile)
	}
}

func TestGatewayStatusQuotaAndDelete(t *testing.T) {
	path := lifecycleSetup(t)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeGatewaySuccess(path, "b", profileFingerprint("b", cfg.Profiles["b"]), time.Now()); err != nil {
		t.Fatal(err)
	}
	if code, _, errb := runProfileCLI([]string{"profile", "delete", "bee", "--json"}, ""); code != 0 {
		t.Fatal(errb)
	}
	if _, err := os.Stat(gatewayStatusPath(path, "b")); !os.IsNotExist(err) {
		t.Fatal("deleted profile retained verification")
	}
	path = setupRetest(t)
	recordRunFailure(path, "a", "quota_exhausted", "no credits")
	stubProbe(t, probeOutcome{ErrorKind: "quota_exhausted"})
	if _, err := retestProfile(context.Background(), path, "b"); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load(path)
	if err != nil || cfg.Profiles["a"].Unavailable == nil || cfg.Profiles["b"].Unavailable == nil {
		t.Fatal("gateway quota did not affect availability", err)
	}
}
