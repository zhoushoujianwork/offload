package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/slots"
	"github.com/zhoushoujianwork/offload/internal/worker"
)

var numberedModel = regexp.MustCompile(`^([a-z][a-z_-]*[-_])([0-9]{1,3}(?:[.-][0-9]{1,3}){0,2})([-_][a-z][a-z_-]*)?$`)
var unstableModel = regexp.MustCompile(`(?i)(preview|experimental|alpha|beta|canary|deprecated|legacy|snapshot|nightly|(?:^|[^a-z])(rc|exp)(?:[^a-z]|$))`)
var safeModel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,150}$`)

func modelSeries(id string) (string, []int) {
	m := numberedModel.FindStringSubmatch(id)
	if m == nil {
		return "", nil
	}
	parts := strings.FieldsFunc(m[2], func(r rune) bool { return r == '.' || r == '-' })
	version := make([]int, 3)
	for i, s := range parts {
		if len(s) > 1 && s[0] == '0' {
			return "", nil
		}
		version[i], _ = strconv.Atoi(s)
	}
	return m[1] + "#" + m[3], version
}

type catalog struct {
	choices     []worker.ModelChoice
	recommended string
	err         error
}

func (c catalog) choose(model, mode string) (string, string) {
	if c.err != nil || len(c.choices) == 0 {
		return "", "catalog_unavailable"
	}
	family, v := modelSeries(model)
	if mode == "family" && family == "" {
		return "", "review"
	}
	best := ""
	ambiguous := false
	for _, m := range c.choices {
		if !safeModel.MatchString(m.ID) || unstableModel.MatchString(m.ID+" "+m.Name) {
			continue
		}
		if mode == "recommended" {
			if c.recommended == m.ID {
				if model == m.ID {
					return "", "current"
				}
				return m.ID, "candidate"
			}
			continue
		}
		if mode != "family" {
			continue
		}
		f, n := modelSeries(m.ID)
		if f != family {
			continue
		}
		switch slices.Compare(n, v) {
		case 1:
			best = m.ID
			v = n
			ambiguous = false
		case 0:
			if best != "" && m.ID != best {
				ambiguous = true
			}
		}
	}
	if ambiguous || mode == "recommended" {
		return "", "review"
	}
	if best == "" {
		return "", "current"
	}
	return best, "candidate"
}

func changeModel(path, name string, p config.Profile, policy config.ModelPolicy, next, observed string, rollback bool) error {
	now := time.Now().UTC()
	change := config.ModelChange{ObservedModel: observed, From: p.Model, To: next, At: now, Rollback: rollback}
	policy.History = append(slices.Clone(policy.History), change)
	if len(policy.History) > 15 {
		policy.History = policy.History[len(policy.History)-15:]
	}
	policy.Checked = &now
	policy.Status = "upgraded"
	if rollback {
		policy.Blocked = p.Model
		policy.Status = "rolled_back"
	}
	return config.StoreModel(path, name, p, next, policy)
}

func upgradeOne(ctx context.Context, path, name string, saved *config.Config, p config.Profile, c catalog, probe func(context.Context, *config.Config, string, config.Profile) probeOutcome) error {
	policy := p.Policy()
	now := time.Now().UTC()
	policy.Checked = &now
	next, status := c.choose(p.Model, policy.Mode)
	policy.Status = status
	if next != "" && next == policy.Blocked {
		policy.Status = "blocked"
		next = ""
	}
	if next != "" {
		if err := config.CheckEnabledAt(path); err != nil {
			return err
		}
		latest, err := config.Load(path)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(latest.Profiles[name], p) || !p.Available() {
			return errors.New("profile changed during model discovery")
		}
		lock, err := lockProfileTest(path, name)
		if err != nil {
			return err
		}
		defer lock.Release()
		candidate := p
		candidate.Model = next
		result := probe(ctx, saved, name, candidate)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := config.CheckEnabledAt(path); err != nil {
			return err
		}
		if result.OK && candidate.AccountAvailable() && (candidate.BackendName() != "codex" || result.ObservedModel == next) {
			if err := changeModel(path, name, p, policy, next, result.ObservedModel, false); err != nil {
				return err
			}
			if isThirdPartyClaudeGateway(candidate) {
				writeGatewaySuccess(path, name, profileFingerprint(name, candidate), now)
			}
			return nil
		}
		policy.Status = "probe_failed"
	}
	return config.StoreModel(path, name, p, p.Model, policy)
}

func cmdUpgrade(args []string, out, stderr io.Writer) int {
	usage := errors.New("usage: offload profile upgrade [--due | NAME [fixed|family|recommended|rollback]]")

	path := config.Path()
	lock, busy, err := slots.LockFile(filepath.Join(filepath.Dir(path), "model-upgrade.lock"))
	if err != nil || busy {
		return fail(stderr, errors.New("model upgrade unavailable or already running"))
	}
	defer lock.Release()
	cfg, err := config.Load(path)
	if err != nil {
		return fail(stderr, err)
	}
	due := len(args) == 1 && args[0] == "--due"
	login := len(args) == 3 && args[0] == "--login"
	if len(args) > 2 && !login {
		return fail(stderr, usage)
	}
	var names []string
	if len(args) > 0 && !due && !login {
		name := args[0]
		p, ok := cfg.Profiles[name]
		if !ok {
			return fail(stderr, errors.New("unknown profile"))
		}
		if len(args) == 2 {
			policy := p.Policy()
			switch args[1] {
			case "fixed", "family", "recommended":
				policy.Mode = args[1]
				policy.Checked = nil
				policy.Status = ""
				err = config.StoreModel(path, name, p, p.Model, policy)
			case "rollback":
				prev := policy.Previous(p.Model)
				if prev == "" {
					return fail(stderr, errors.New("no previous model"))
				}
				err = changeModel(path, name, p, policy, prev, "", true)
			default:
				return fail(stderr, usage)
			}
			if err != nil {
				return fail(stderr, err)
			}
			return 0
		}
		names = []string{name}
	} else {
		for name := range cfg.Profiles {
			names = append(names, name)
		}
		slices.Sort(names)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dir, err := os.MkdirTemp("", "offload-catalog-")
	if err != nil {
		return fail(stderr, err)
	}
	defer os.RemoveAll(dir)
	catalogs := map[string]catalog{}
	for _, name := range names {
		if ctx.Err() != nil {
			return fail(stderr, ctx.Err())
		}
		if err := config.CheckEnabledAt(path); err != nil {
			return fail(stderr, err)
		}
		cfg, err = config.Load(path)
		if err != nil {
			return fail(stderr, err)
		}
		p, ok := cfg.Profiles[name]
		policy := p.Policy()
		if !ok || p.Disabled || p.Unavailable != nil || !p.AccountAvailable() || (policy.Mode != "family" && policy.Mode != "recommended") {
			continue
		}
		if login && (p.BackendName() != args[1] || p.AccountID() == "" || p.AccountID() != args[2]) {
			continue
		}
		if due && policy.Checked != nil && time.Since(*policy.Checked) < 6*time.Hour {
			continue
		}
		key := p.BackendName() + ":" + p.AccountID()
		if isThirdPartyClaudeGateway(p) {
			key = "gateway:" + name
		}
		c, found := catalogs[key]
		if !found {
			lookup, cancel := context.WithTimeout(ctx, 25*time.Second)
			c.choices, c.recommended, _, c.err = worker.DiscoverModels(lookup, p, dir)
			cancel()
			catalogs[key] = c
		}
		if ctx.Err() != nil {
			return fail(stderr, ctx.Err())
		}
		if err := upgradeOne(ctx, path, name, cfg, p, c, probeSelected); err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintln(out, name, "checked")
	}
	return 0
}

// Roll back only the exact configuration used by a new run. Never replay the task.
func rollbackRejectedModel(path, name string, p config.Profile, kind, msg string) bool {
	policy := p.Policy()
	prev := policy.Previous(p.Model)
	if prev == "" || policy.Mode == "fixed" {
		return false
	}
	_, category := config.ClassifyFailure(kind, msg)
	parameter := regexp.MustCompile(`(?i)(unsupported|not supported|invalid|not allowed).{0,45}(reasoning.effort|service.tier|model)|(reasoning.effort|service.tier|model).{0,45}(unsupported|not supported|not available|not allowed|does not exist|access denied)`)
	permission := category == "authentication failed" && regexp.MustCompile(`(?i)(no access to|does not have access to|permission denied for) (the )?model|model.{0,80}(access denied|not permitted)`).MatchString(msg)
	if !permission && category != "model not available" && !(kind == "execution" && category == "" && parameter.MatchString(msg)) {
		return false
	}
	return changeModel(path, name, p, policy, prev, "", true) == nil
}
