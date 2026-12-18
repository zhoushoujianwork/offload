package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const legacyModelCfg = `{"default":"a","future":{"keep":[1,2]},"caller_defaults":{"codex":"b"},"profiles":{
 "a":{"base_url":"https://a.example","model":"m-a","token":"tok-a","extra":true},
 "b":{"backend":"codex","model":"m-b","aliases":["bee"]}}}`

func TestModelForUsesOnlyGlobalDefault(t *testing.T) {
	var nilCfg *Config
	if nilCfg.ModelFor("x") != "" {
		t.Fatal("nil config")
	}
	c := &Config{}
	if c.ModelFor("") != "" || c.ModelFor("codex") != "" {
		t.Fatal("empty config must return empty model")
	}
	c = &Config{DefaultModel: "global", CallerModels: map[string]string{"codex": "mapped", "unspecified": "ignored"}}
	for caller, want := range map[string]string{"codex": "global", "other": "global", "": "global", "unspecified": "global"} {
		if got := c.ModelFor(caller); got != want {
			t.Errorf("ModelFor(%q) = %q, want %q", caller, got, want)
		}
	}
	c = &Config{CallerModels: map[string]string{"codex": "mapped"}}
	if c.ModelFor("codex") != "" || c.ModelFor("other") != "" {
		t.Fatal("legacy caller mapping affected model selection")
	}
}

func TestOldConfigHasNoModelDefaults(t *testing.T) {
	path := writeCfg(t, legacyModelCfg)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.DefaultModel != "" || c.CallerModels != nil || c.ModelFor("codex") != "" {
		t.Fatalf("%+v", c)
	}
	if name, mapped := c.DefaultFor("codex"); name != "b" || !mapped {
		t.Fatal(name, mapped)
	}
}

func TestSetModelDefaultRoundTripKeepsLegacyAndUnknown(t *testing.T) {
	path := writeCfg(t, legacyModelCfg)
	if err := SetModelDefault(path, "", "claude:opus-4.1"); err != nil {
		t.Fatal(err)
	}
	if err := SetModelDefault(path, "Codex", "openai:gpt-5/high"); err != nil {
		t.Fatal(err)
	}
	if err := SetModelDefault(path, "chat", "raw_id.v2"); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.DefaultModel != "claude:opus-4.1" || c.CallerModels["codex"] != "openai:gpt-5/high" || c.CallerModels["chat"] != "raw_id.v2" || c.ModelFor("x") != "claude:opus-4.1" {
		t.Fatalf("%+v", c)
	}
	// Legacy selection is untouched and still readable.
	if name, mapped := c.DefaultFor("codex"); name != "b" || !mapped || c.Default != "a" {
		t.Fatal(name, mapped, c.Default)
	}
	before, after := decodeAny(t, legacyModelCfg), decodeAny(t, readFile(t, path))
	for _, key := range []string{"default", "future", "caller_defaults", "profiles"} {
		if !reflect.DeepEqual(before[key], after[key]) {
			t.Errorf("%s changed: %v -> %v", key, before[key], after[key])
		}
	}
	// Clearing removes the keys and keeps everything else.
	for _, caller := range []string{"codex", "chat", ""} {
		if err := SetModelDefault(path, caller, ""); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(decodeAny(t, legacyModelCfg), decodeAny(t, readFile(t, path))) {
		t.Fatal("clearing did not restore the original document:\n" + readFile(t, path))
	}
}

func TestSetModelDefaultIdempotentAndClearUnsetDoNotWrite(t *testing.T) {
	path := writeCfg(t, legacyModelCfg)
	for _, caller := range []string{"", "codex"} {
		if err := SetModelDefault(path, caller, ""); err != nil {
			t.Fatal(err)
		}
	}
	if readFile(t, path) != legacyModelCfg {
		t.Fatal("clearing an unset selection rewrote the file")
	}
	for _, caller := range []string{"", "codex"} {
		if err := SetModelDefault(path, caller, "m"); err != nil {
			t.Fatal(err)
		}
	}
	saved := readFile(t, path)
	for _, caller := range []string{"", "codex"} {
		if err := SetModelDefault(path, caller, "m"); err != nil {
			t.Fatal(err)
		}
	}
	if readFile(t, path) != saved {
		t.Fatal("repeating the same selection rewrote the file")
	}
	if err := SetModelDefault(path, "", "  "); err == nil {
		t.Fatal("blank model accepted")
	}
	if readFile(t, path) != saved {
		t.Fatal("rejected value changed the file")
	}
}

func TestSetModelDefaultRejectsBadInputWithoutWriting(t *testing.T) {
	long := strings.Repeat("m", MaxModelIDBytes+1)
	for _, tc := range []struct{ caller, model string }{
		{"", "has space"}, {"", "tab\tid"}, {"", "line\nbreak"}, {"", "nul\x00id"}, {"", "ünï"},
		{"", "-flag"}, {"", long}, {"codex", "has space"},
		{"unspecified", "m"}, {"UNSPECIFIED", "m"}, {"bad caller", "m"}, {"-x", "m"}, {strings.Repeat("a", 65), "m"},
	} {
		path := writeCfg(t, legacyModelCfg)
		if err := SetModelDefault(path, tc.caller, tc.model); err == nil {
			t.Errorf("accepted caller %q model %q", tc.caller, tc.model)
		}
		if readFile(t, path) != legacyModelCfg {
			t.Errorf("rejected input changed the file: %q %q", tc.caller, tc.model)
		}
	}
	// A maximum-size id is valid, and an unspecified caller cannot be cleared into existence.
	path := writeCfg(t, legacyModelCfg)
	if err := SetModelDefault(path, "", strings.Repeat("m", MaxModelIDBytes)); err != nil {
		t.Fatal(err)
	}
	if err := SetModelDefault(path, "unspecified", ""); err == nil {
		t.Fatal("unspecified caller accepted for clear")
	}
	// Malformed stored values are reported and left alone.
	for _, tc := range []struct{ doc, caller string }{
		{`{"caller_models":[]}`, "a"}, {`{"caller_models":{"a":1}}`, "a"}, {`{"default_model":5}`, ""},
	} {
		path := writeCfg(t, tc.doc)
		if err := SetModelDefault(path, tc.caller, "m"); err == nil {
			t.Errorf("accepted %s", tc.doc)
		}
		if readFile(t, path) != tc.doc {
			t.Errorf("malformed config changed: %s", tc.doc)
		}
	}
}

func TestLoadValidatesModelDefaults(t *testing.T) {
	for _, tc := range []struct{ name, doc string }{
		{"default type", `{"default_model":5}`},
		{"default space", `{"default_model":"a b"}`},
		{"default option", `{"default_model":"-m"}`},
		{"default long", `{"default_model":"` + strings.Repeat("x", MaxModelIDBytes+1) + `"}`},
		{"callers array", `{"caller_models":["m"]}`},
		{"caller value type", `{"caller_models":{"a":1}}`},
		{"caller value empty", `{"caller_models":{"a":""}}`},
		{"caller value ctrl", `{"caller_models":{"a":"x\u0007y"}}`},
		{"caller key upper", `{"caller_models":{"Codex":"m"}}`},
		{"caller key unspecified", `{"caller_models":{"unspecified":"m"}}`},
		{"caller key empty", `{"caller_models":{"":"m"}}`},
	} {
		if _, err := Load(writeCfg(t, tc.doc)); err == nil {
			t.Errorf("%s: loaded %s", tc.name, tc.doc)
		}
	}
	valid := `{"default_model":"backend:raw/id@1","caller_models":{"a.b-c_d":"x:y"},"caller_models_future":1}`
	c, err := Load(writeCfg(t, valid))
	if err != nil || c.DefaultModel != "backend:raw/id@1" || c.CallerModels["a.b-c_d"] != "x:y" {
		t.Fatalf("%+v %v", c, err)
	}
	// An explicit null or empty set is the same as unset.
	if c, err := Load(writeCfg(t, `{"default_model":"","caller_models":null}`)); err != nil || c.ModelFor("a") != "" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestSetModelDefaultBoundsCallerCount(t *testing.T) {
	path := writeCfg(t, `{}`)
	for i := 0; i < maxCallerModels; i++ {
		if err := SetModelDefault(path, "c"+itoa(i), "m"); err != nil {
			t.Fatal(i, err)
		}
	}
	if err := SetModelDefault(path, "overflow", "m"); err == nil {
		t.Fatal("caller_models grew past its bound")
	}
	if err := SetModelDefault(path, "c0", "n"); err != nil {
		t.Fatal("updating an existing caller must still work", err)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for ; i > 0; i /= 10 {
		b = append([]byte{byte('0' + i%10)}, b...)
	}
	return string(b)
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSetModelDefaultCreatesMissingConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.json")
	if err := SetModelDefault(path, "", "m"); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(path); err != nil || c.ModelFor("") != "m" {
		t.Fatalf("%+v %v", c, err)
	}
}
