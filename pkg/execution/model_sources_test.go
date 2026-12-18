package execution

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListModelSourcesRedactsAndGroups(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", root)
	path := filepath.Join(root, "config.json")
	const body = `{"disabled":true,"profiles":{
		"cc-haiku":{"backend":"claude","base_url":"https://hidden.invalid","token":"private-token","model":"haiku"},
		"cc-sonnet":{"backend":"claude","base_url":"https://hidden.invalid","token":"private-token","model":"sonnet"},
		"claude-local":{"backend":"claude","auth_mode":"native","model":"sonnet"}
	}}`
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}

	sources, err := ListModelSources(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 2 || sources[0].Kind != ModelSourceLocal ||
		sources[1].ID != "gateway:cc-haiku" || sources[1].Kind != ModelSourceGateway ||
		sources[0].Status != "disabled" || sources[1].Status != "disabled" {
		t.Fatalf("unexpected sources: %+v", sources)
	}
	data, err := json.Marshal(sources)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "hidden.invalid") || strings.Contains(string(data), "private-token") {
		t.Fatal("source returned private configuration")
	}
}
