package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/worker"
)

func testCatalog(ids ...string) catalog {
	c := catalog{}
	for _, id := range ids {
		c.choices = append(c.choices, worker.ModelChoice{ID: id})
	}
	return c
}

func TestFamilyUpgradeSelection(t *testing.T) {
	c := testCatalog("nova-6.10-max", "nova-7.0-mini", "nova-6.9-max", "nova-7.1-max-preview", "nova-6.1-max", "orbit-plus-5-12", "nova-6.11-max")
	c.choices[len(c.choices)-1].Name = "Experimental"
	c.recommended = "nova-7.0-mini"
	for _, tc := range []struct{ model, mode, want string }{
		{"nova-6.1-max", "family", "nova-6.10-max"},
		{"orbit-plus-5-9", "family", "orbit-plus-5-12"},
		{"nova-6.10-max", "family", ""},
		{"nova-6.10-max", "fixed", ""},
		{"nova-6.10-max", "recommended", "nova-7.0-mini"},
		{"nova-latest", "family", ""},
		{"nova-6.9-mini", "family", "nova-7.0-mini"},
	} {
		got, _ := c.choose(tc.model, tc.mode)
		if got != tc.want {
			t.Errorf("%v got %q", tc, got)
		}
	}
	if next, status := testCatalog("x-2.0", "x-2-0").choose("x-1.0", "family"); next != "" || status != "review" {
		t.Fatal(next, status)
	}
}

func TestFamilyUpgradeDefaults(t *testing.T) {
	for _, p := range []config.Profile{{Backend: "codex", CodexAccount: "one"}, {Backend: "claude", Account: "two", AuthMode: "native"}, {Backend: "agy", Account: "three"}} {
		if p.Policy().Mode != "family" {
			t.Fatal(p.Backend)
		}
		p.ModelPolicy = &config.ModelPolicy{Mode: "fixed"}
		if p.Policy().Mode != "fixed" {
			t.Fatal("lost explicit selection")
		}
	}
	if (config.Profile{Backend: "claude", BaseURL: "https://example.invalid"}).Policy().Mode != "fixed" {
		t.Fatal("gateway implicitly enrolled")
	}
}

func TestFamilyUpgradeProbeAndRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	raw := `{"default":"a","profiles":{"a":{"backend":"codex","model":"nova-2.1-sol","reasoning_effort":"medium","service_tier":"priority","custom":42,"model_policy":{"mode":"family"}}}}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	read := func() (*config.Config, config.Profile) {
		s, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return s, s.Profiles["a"]
	}
	c := testCatalog("nova-2.2-sol")
	calls := 0
	try := func(ok bool, observed string) {
		s, p := read()
		err := upgradeOne(context.Background(), path, "a", s, p, c, func(_ context.Context, _ *config.Config, _ string, candidate config.Profile) probeOutcome {
			calls++
			if candidate.Model != "nova-2.2-sol" || candidate.ReasoningEffort != "medium" || candidate.ServiceTier != "priority" {
				t.Fatal("wrong candidate")
			}
			return probeOutcome{OK: ok, ObservedModel: observed}
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	try(false, "")
	try(true, "nova-2.1-sol")
	try(true, "")
	_, old := read()
	if old.Model != "nova-2.1-sol" || old.Policy().Status != "probe_failed" {
		t.Fatal("changed on probe failure")
	}
	try(true, "nova-2.2-sol")
	_, updated := read()
	if updated.Model != "nova-2.2-sol" || updated.Policy().Previous(updated.Model) != old.Model || updated.Policy().History[0].ObservedModel != updated.Model {
		t.Fatal("upgrade missing")
	}
	if err := config.StoreModel(path, "a", old, old.Model, old.Policy()); err == nil {
		t.Fatal("stale result overwrote model")
	}
	if rollbackRejectedModel(path, "a", updated, "quota_exhausted", "model not available") {
		t.Fatal("quota rollback")
	}
	if !rollbackRejectedModel(path, "a", updated, "execution", "unsupported reasoning effort") {
		t.Fatal("rollback failed")
	}
	try(true, "nova-2.2-sol")
	_, final := read()
	if calls != 4 || final.Model != old.Model || final.Policy().Status != "blocked" {
		t.Fatal("retried blocked model")
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `"custom": 42`) {
		t.Fatal("lost extra setting")
	}
}
