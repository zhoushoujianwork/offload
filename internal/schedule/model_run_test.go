//go:build unix

package schedule

import (
	"strings"
	"testing"
	"time"
)

// A due task launches the child with exactly the stored route: a model-only task sends -m and no
// -p, --prefer or --caller, and a pinned task still sends -p.
func TestScheduledRunSendsOnlyTheStoredRoute(t *testing.T) {
	cases := []struct {
		name           string
		profile, model string
		want, never    []string
	}{
		{"model only", "", "claude-sonnet-4-5", []string{"--model claude-sonnet-4-5"}, []string{"-p ", "--prefer", "--caller "}},
		{"default", "", "", nil, []string{"-p ", "-m ", "--prefer", "--caller "}},
		{"pinned profile and model", "cheap", "m-2", []string{"-p cheap", "-m m-2"}, []string{"--prefer", "--caller "}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, st, clk, callsFile := newSched(t)
			addTask(t, st, t0, "1h", func(x *Task) {
				x.Profile, x.Model, x.Policy = c.profile, c.model, "managed-development"
				x.RouteModel = c.profile == "" && c.model != ""
				x.Write = true
			})
			clk.set(t0.Add(time.Hour + 5*time.Second))
			if err := s.Tick(); err != nil {
				t.Fatal(err)
			}
			s.Wait()
			if n := nCalls(t, callsFile); n != 1 {
				t.Fatalf("runs = %d, want 1", n)
			}
			line := calls(t, callsFile)[0]
			for _, want := range append(c.want, "--execution-policy managed-development", "-w") {
				if !strings.Contains(line, want) {
					t.Errorf("argv %q missing %q", line, want)
				}
			}
			for _, never := range c.never {
				if strings.Contains(line, never) {
					t.Errorf("argv %q must not contain %q", line, never)
				}
			}
		})
	}
}
