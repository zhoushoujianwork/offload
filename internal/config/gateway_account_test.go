package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func decodeAny(t *testing.T, doc string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(doc), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

const gatewayCfg = `{"default":"legacy","future":{"keep":true},"caller_defaults":{"chat":"legacy"},"profiles":{
 "legacy":{"base_url":"https://gw.example","model":"m1","token_cmd":"echo secret","aliases":["old"],"extra":1},
 "twin":{"base_url":"https://gw.example","model":"m2","token_cmd":"echo secret","token":"ignored","aliases":["twin-alias"]},
 "tokentwin":{"base_url":"https://gw.example","model":"m3","token":"literal"},
 "tokentwin2":{"base_url":"https://gw.example","model":"m4","token":"literal"},
 "otherurl":{"base_url":"https://other.example","model":"m5","token_cmd":"echo secret"},
 "othercmd":{"base_url":"https://gw.example","model":"m6","token_cmd":"echo different"},
 "native":{"auth_mode":"native","model":"m7"},
 "cx":{"backend":"codex","model":"c"}}}`

func TestUpdateGatewayRotatesTheGroupWithLegacyModelsIntact(t *testing.T) {
	path := writeCfg(t, gatewayCfg)
	before, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	from := before.Profiles["legacy"]
	to := from
	to.BaseURL, to.Token, to.TokenCmd = "https://rotated.example", "rotated-key", ""
	if err := UpdateGatewayConnection(path, "legacy", from, to); err != nil {
		t.Fatal(err)
	}
	after, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, old := range before.Profiles {
		got := after.Profiles[name]
		if name == "legacy" || name == "twin" {
			if got.Model != old.Model || !got.SameGatewayAccount(to) || !reflect.DeepEqual(got.Aliases, old.Aliases) {
				t.Fatalf("mapped gateway profile lost its binding: %s", name)
			}
		} else if !reflect.DeepEqual(got, old) {
			t.Fatalf("unrelated profile changed: %s", name)
		}
	}
	saved := readFile(t, path)
	if err := UpdateGatewayConnection(path, "legacy", from, to); err == nil || readFile(t, path) != saved {
		t.Fatal("a stale credential update was accepted")
	}
}

func addAccount(t *testing.T, path, name string, p Profile) error {
	t.Helper()
	p.GatewayAccount = true
	return SaveProfile(path, name, p, true)
}

func TestAddGatewayAccountWithoutModelKeepsDefault(t *testing.T) {
	path := writeCfg(t, gatewayCfg)
	t.Setenv("OFFLOAD_PROFILE", "")
	if err := addAccount(t, path, "acct", Profile{BaseURL: "https://new.example/v1", TokenCmd: "echo t", Aliases: []string{"acct-a"}, Endpoint: EndpointLLM}); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Default != "legacy" {
		t.Fatalf("default switched to %q", c.Default)
	}
	raw := decodeAny(t, readFile(t, path))
	if !reflect.DeepEqual(raw["future"], map[string]any{"keep": true}) {
		t.Fatal("unknown JSON lost")
	}
	acct := raw["profiles"].(map[string]any)["acct"].(map[string]any)
	if acct["gateway_account"] != true || acct["model"] != "" {
		t.Fatal(acct)
	}
	// Old records do not gain the marker.
	if _, ok := raw["profiles"].(map[string]any)["legacy"].(map[string]any)["gateway_account"]; ok {
		t.Fatal("marker leaked into legacy record")
	}
	// Administrative access works, running does not.
	name, p, err := c.Resolve("acct-a")
	if err != nil || name != "acct" || !p.GatewayAccount {
		t.Fatal(name, p, err)
	}
	for _, ref := range []string{"acct", "acct-a"} {
		if _, _, err := c.ResolveForRun(ref); err == nil || !strings.Contains(err.Error(), "select a model") {
			t.Errorf("ResolveForRun(%q) = %v", ref, err)
		}
	}
	t.Setenv("OFFLOAD_PROFILE", "acct")
	if _, _, err := c.ResolveForRun(""); err == nil || !strings.Contains(err.Error(), "select a model") {
		t.Fatal("OFFLOAD_PROFILE reached an account-only record:", err)
	}
	t.Setenv("OFFLOAD_PROFILE", "")
	// Not a choice, not a default, not a fallback.
	if strings.Contains(c.ProfileChoices(), "acct") {
		t.Fatal(c.ProfileChoices())
	}
	if err := SetDefault(path, "acct"); err == nil || !strings.Contains(err.Error(), "select a model") {
		t.Fatal(err)
	}
	if err := SetCallerDefault(path, "chat", "acct-a"); err == nil || !strings.Contains(err.Error(), "select a model") {
		t.Fatal(err)
	}
	if err := SetModel(path, "acct", "m"); err == nil {
		t.Fatal("SetModel stored a model into an account-only record")
	}
	if c2, _ := Load(path); c2.Profiles["acct"].Model != "" {
		t.Fatal("model stored")
	}
}

func TestAccountOnlyIsExcludedFromAutomaticFallback(t *testing.T) {
	cfg := Config{Default: "acct", Profiles: map[string]Profile{
		"acct": {BaseURL: "https://x.example", TokenCmd: "c", GatewayAccount: true},
		"a":    {BaseURL: "https://x.example", Model: "m", TokenCmd: "c"},
	}}
	if got := cfg.EffectiveDefault(); got != "a" {
		t.Fatalf("EffectiveDefault = %q", got)
	}
	cfg.Profiles["a"] = Profile{BaseURL: "https://x.example", Model: "m", TokenCmd: "c", Disabled: true}
	if got := cfg.EffectiveDefault(); got != "acct" {
		t.Fatalf("with nothing runnable the saved default is returned unchanged, got %q", got)
	}
	if _, _, err := cfg.ResolveForRun(""); err == nil {
		t.Fatal("ran an account-only default")
	}
	// A name sorted before the only runnable profile must not win the automatic fallback.
	cfg = Config{Default: "z", Profiles: map[string]Profile{
		"z":     {Backend: "codex", Disabled: true},
		"aaa":   {BaseURL: "https://x.example", TokenCmd: "c", GatewayAccount: true},
		"other": {Backend: "codex"},
	}}
	if got := cfg.EffectiveDefault(); got != "other" {
		t.Fatalf("EffectiveDefault = %q", got)
	}
}

func TestAddGatewayAccountRejectsUnsafeRecords(t *testing.T) {
	for name, p := range map[string]Profile{
		"model set":     {BaseURL: "https://x.example", TokenCmd: "c", Model: "m"},
		"no credential": {BaseURL: "https://x.example"},
		"no url":        {TokenCmd: "c"},
		"file url":      {BaseURL: "file:///tmp/x", TokenCmd: "c"},
		"no host":       {BaseURL: "https:///x", TokenCmd: "c"},
		"userinfo":      {BaseURL: "https://user:pw@x.example", Token: "t"},
		"user only":     {BaseURL: "https://user@x.example", Token: "t"},
		"codex":         {Backend: "codex", BaseURL: "https://x.example", TokenCmd: "c"},
		"agy":           {Backend: "agy"},
		"native":        {AuthMode: AuthModeNative},
		"bad endpoint":  {BaseURL: "https://x.example", TokenCmd: "c", Endpoint: "zzz"},
	} {
		path := writeCfg(t, gatewayCfg)
		if err := addAccount(t, path, "acct", p); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if readFile(t, path) != gatewayCfg {
			t.Errorf("%s: rejected save changed the file", name)
		}
	}
	// The marker is only for new records.
	path := writeCfg(t, gatewayCfg)
	p := Profile{BaseURL: "https://gw.example", TokenCmd: "echo secret", GatewayAccount: true}
	if err := SaveProfile(path, "legacy", p, false); err == nil {
		t.Fatal("marker retrofitted into a profile that runs")
	}
	if readFile(t, path) != gatewayCfg {
		t.Fatal("rejected edit changed the file")
	}
	// A duplicate name is still refused.
	if err := addAccount(t, path, "legacy", Profile{BaseURL: "https://x.example", TokenCmd: "c"}); err == nil {
		t.Fatal("duplicate accepted")
	}
}

func TestGatewayAccountEditKeepsMarkerAndPausedAddDoesNotNeedDefault(t *testing.T) {
	path := writeCfg(t, gatewayCfg)
	// A paused account can be added while the default is unrelated, and edited afterwards.
	if err := addAccount(t, path, "acct", Profile{BaseURL: "https://x.example", TokenCmd: "c", Disabled: true}); err != nil {
		t.Fatal(err)
	}
	c, _ := Load(path)
	if c.Default != "legacy" || !c.Profiles["acct"].Disabled || !c.Profiles["acct"].GatewayAccount {
		t.Fatalf("%+v", c)
	}
	edit := c.Profiles["acct"]
	edit.BaseURL = "https://y.example"
	edit.UseFor = "bulk"
	if err := SaveProfile(path, "acct", edit, false); err != nil {
		t.Fatal(err)
	}
	c, _ = Load(path)
	got := c.Profiles["acct"]
	if got.BaseURL != "https://y.example" || got.UseFor != "bulk" || !got.GatewayAccount || !got.Disabled || c.Default != "legacy" {
		t.Fatalf("%+v default=%s", got, c.Default)
	}
	// Dropping the marker needs a model, which makes it a normal profile again.
	got.GatewayAccount, got.Model = false, ""
	if err := SaveProfile(path, "acct", got, false); err == nil {
		t.Fatal("model-less gateway without marker accepted")
	}
	got.Model = "m"
	if err := SaveProfile(path, "acct", got, false); err != nil {
		t.Fatal(err)
	}
	raw := decodeAny(t, readFile(t, path))
	if _, ok := raw["profiles"].(map[string]any)["acct"].(map[string]any)["gateway_account"]; ok {
		t.Fatal("marker survived conversion")
	}
}

func TestLoadValidatesGatewayAccountMarker(t *testing.T) {
	for name, doc := range map[string]string{
		"model":    `{"profiles":{"a":{"gateway_account":true,"base_url":"https://x","token":"t","model":"m"}}}`,
		"codex":    `{"profiles":{"a":{"gateway_account":true,"backend":"codex"}}}`,
		"native":   `{"profiles":{"a":{"gateway_account":true,"auth_mode":"native"}}}`,
		"no auth":  `{"profiles":{"a":{"gateway_account":true,"base_url":"https://x"}}}`,
		"userinfo": `{"profiles":{"a":{"gateway_account":true,"base_url":"https://u:p@x","token":"t"}}}`,
		"scheme":   `{"profiles":{"a":{"gateway_account":true,"base_url":"ftp://x","token":"t"}}}`,
		"type":     `{"profiles":{"a":{"gateway_account":"yes"}}}`,
	} {
		if _, err := Load(writeCfg(t, doc)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
	if _, err := Load(writeCfg(t, `{"profiles":{"a":{"gateway_account":true,"base_url":"https://x","token":"t","future":1}}}`)); err != nil {
		t.Fatal(err)
	}
}

func TestRunWithModelCopy(t *testing.T) {
	path := writeCfg(t, gatewayCfg)
	if err := addAccount(t, path, "acct", Profile{BaseURL: "https://x.example", TokenCmd: "c"}); err != nil {
		t.Fatal(err)
	}
	c, _ := Load(path)
	name, p, err := c.ResolveForRunModel("acct", "backend:raw-1")
	if err != nil || name != "acct" || p.Model != "backend:raw-1" || p.GatewayAccount || p.IsAccountOnly() {
		t.Fatal(name, p, err)
	}
	if c.Profiles["acct"].Model != "" || !c.Profiles["acct"].GatewayAccount {
		t.Fatal("runtime copy mutated the stored record")
	}
	for _, bad := range []string{"", "a b", "-x"} {
		if _, _, err := c.ResolveForRunModel("acct", bad); err == nil {
			t.Errorf("accepted model %q", bad)
		}
	}
	if _, _, err := c.ResolveForRunModel("cx", "m"); err == nil {
		t.Fatal("Codex profile took a selected model")
	}
	if err := SetGatewayAccountDisabled(path, "acct", true); err != nil {
		t.Fatal(err)
	}
	c, _ = Load(path)
	if _, _, err := c.ResolveForRunModel("acct", "m"); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatal("paused account ran:", err)
	}
}

func TestSetGatewayAccountDisabledPausesEquivalentGroupOnly(t *testing.T) {
	path := writeCfg(t, gatewayCfg)
	if err := SetGatewayAccountDisabled(path, "legacy", true); err != nil {
		t.Fatal("the default may be paused as an account:", err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	disabled := map[string]bool{"legacy": true, "twin": true}
	for name, p := range c.Profiles {
		if p.Disabled != disabled[name] {
			t.Errorf("%s disabled=%v", name, p.Disabled)
		}
	}
	if c.Default != "legacy" || c.CallerDefaults["chat"] != "legacy" {
		t.Fatal("legacy default or caller mapping changed")
	}
	// Aliases and legacy references are gated; the legacy name is also gated for inspection-free runs.
	for _, ref := range []string{"legacy", "old", "twin", "twin-alias"} {
		if _, _, err := c.ResolveForRun(ref); err == nil || !strings.Contains(err.Error(), "disabled") {
			t.Errorf("ResolveForRun(%q) = %v", ref, err)
		}
		if _, _, err := c.Resolve(ref); err != nil {
			t.Errorf("Resolve(%q) must still inspect: %v", ref, err)
		}
	}
	for _, ref := range []string{"tokentwin", "tokentwin2", "otherurl", "othercmd", "native", "cx"} {
		if _, _, err := c.ResolveForRun(ref); err != nil {
			t.Errorf("unrelated %q refused: %v", ref, err)
		}
	}
	// Unknown JSON survives byte-for-byte per record.
	before, after := decodeAny(t, gatewayCfg), decodeAny(t, readFile(t, path))
	if after["profiles"].(map[string]any)["legacy"].(map[string]any)["extra"] != float64(1) || !reflect.DeepEqual(before["future"], after["future"]) {
		t.Fatal("unknown JSON lost")
	}
	// Re-enabling from an equivalent record resumes the whole group, repeating is a no-op.
	if err := SetGatewayAccountDisabled(path, "twin", false); err != nil {
		t.Fatal(err)
	}
	resumed := readFile(t, path)
	if err := SetGatewayAccountDisabled(path, "legacy", false); err != nil {
		t.Fatal(err)
	}
	if readFile(t, path) != resumed {
		t.Fatal("repeated resume rewrote the file")
	}
	c, _ = Load(path)
	for name, p := range c.Profiles {
		if p.Disabled {
			t.Errorf("%s still disabled", name)
		}
	}
}

func TestSetGatewayAccountDisabledGroupsByEffectiveAuth(t *testing.T) {
	path := writeCfg(t, gatewayCfg)
	// A literal-token group is separate from the token_cmd group, and a token_cmd record ignores its token.
	if err := SetGatewayAccountDisabled(path, "tokentwin2", true); err != nil {
		t.Fatal(err)
	}
	c, _ := Load(path)
	for name, p := range c.Profiles {
		if want := name == "tokentwin" || name == "tokentwin2"; p.Disabled != want {
			t.Errorf("%s disabled=%v", name, p.Disabled)
		}
	}
	if got := c.GatewayAccountGroup("twin"); !reflect.DeepEqual(got, []string{"legacy", "twin"}) {
		t.Fatal(got)
	}
	if got := c.GatewayAccountGroup("cx"); got != nil {
		t.Fatal(got)
	}
}

func TestSetGatewayAccountDisabledIncludesAccountOnlyAndPausedRecords(t *testing.T) {
	path := writeCfg(t, gatewayCfg)
	if err := addAccount(t, path, "acct", Profile{BaseURL: "https://gw.example", TokenCmd: "echo secret"}); err != nil {
		t.Fatal(err)
	}
	if err := SetGatewayAccountDisabled(path, "acct", true); err != nil {
		t.Fatal(err)
	}
	c, _ := Load(path)
	for _, name := range []string{"acct", "legacy", "twin"} {
		if !c.Profiles[name].Disabled {
			t.Errorf("%s not paused", name)
		}
	}
	if c.Default != "legacy" {
		t.Fatal("default changed")
	}
	// A paused account-only marker can be edited without touching the default.
	p := c.Profiles["acct"]
	p.UseFor = "note"
	if err := SaveProfile(path, "acct", p, false); err != nil {
		t.Fatal(err)
	}
	// Per-profile guards are unchanged: the paused default is not disableable through the legacy path.
	if err := SetProfileDisabled(path, "legacy", true); err == nil {
		t.Fatal("legacy guard removed")
	}
	if err := SetGatewayAccountDisabled(path, "acct", false); err != nil {
		t.Fatal(err)
	}
	c, _ = Load(path)
	for name, p := range c.Profiles {
		if p.Disabled {
			t.Errorf("%s still paused", name)
		}
	}
}

func TestSetGatewayAccountDisabledRejectsAndLeavesFileAlone(t *testing.T) {
	for name, target := range map[string]string{"missing": "nope", "empty": "", "alias": "old", "native": "native", "codex": "cx"} {
		path := writeCfg(t, gatewayCfg)
		if err := SetGatewayAccountDisabled(path, target, true); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if readFile(t, path) != gatewayCfg {
			t.Errorf("%s: changed the file", name)
		}
	}
	for _, doc := range []string{`{"profiles":{"a":{"base_url":"https://x"}}}`, `{"profiles":{"a":{"token":"t"}}}`, `{}`, `{"profiles":[]}`, `{"profiles":{"a":null}}`} {
		path := writeCfg(t, doc)
		if err := SetGatewayAccountDisabled(path, "a", true); err == nil {
			t.Errorf("accepted %s", doc)
		}
		if readFile(t, path) != doc {
			t.Errorf("changed %s", doc)
		}
	}
	// A malformed unrelated record cannot be matched and is left alone.
	doc := `{"profiles":{"a":{"base_url":"https://x","token":"t","model":"m"},"b":[1],"c":{"base_url":"https://x","token":"t","model":"m"}}}`
	path := writeCfg(t, doc)
	if err := SetGatewayAccountDisabled(path, "a", true); err != nil {
		t.Fatal(err)
	}
	raw := decodeAny(t, readFile(t, path))["profiles"].(map[string]any)
	if !reflect.DeepEqual(raw["b"], []any{float64(1)}) || raw["c"].(map[string]any)["disabled"] != true {
		t.Fatal(raw)
	}
}

func TestGlobalSwitchAndProfileGuardsAreIndependentOfAccountPause(t *testing.T) {
	path := writeCfg(t, gatewayCfg)
	if err := SetGatewayAccountDisabled(path, "legacy", true); err != nil {
		t.Fatal(err)
	}
	if err := CheckEnabledAt(path); err != nil {
		t.Fatal("account pause toggled the global switch:", err)
	}
	if err := SetDisabled(path, true); err != nil {
		t.Fatal(err)
	}
	if err := SetGatewayAccountDisabled(path, "legacy", false); err != nil {
		t.Fatal(err)
	}
	if err := CheckEnabledAt(path); err != ErrDisabled {
		t.Fatal("account resume must not clear the global switch:", err)
	}
	if err := SetDisabled(path, false); err != nil {
		t.Fatal(err)
	}
	c, _ := Load(path)
	for name, p := range c.Profiles {
		if p.Disabled {
			t.Errorf("%s disabled", name)
		}
	}
	// The existing per-profile guards still apply to the default and to caller mappings.
	if err := SetProfileDisabled(path, "legacy", true); err == nil {
		t.Fatal("disabled default")
	}
	if err := SetProfileDisabled(path, "twin", true); err != nil {
		t.Fatal(err)
	}
	if err := DeleteProfile(path, "legacy"); err == nil {
		t.Fatal("deleted default")
	}
}
