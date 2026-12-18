package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/modelpool"
)

const modelsUsage = `usage: offload models [--json] [--refresh]
  offload models default [MODEL|--clear] [--json]
  offload models account catalog ID --json [--refresh]
  offload models account save --json
  offload models gateway save --json
  offload models gateway enable|disable NAME [--json]`

var gatewayName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type modelDefaultsResponse struct {
	SchemaVersion int               `json:"schema_version"`
	DefaultModel  string            `json:"default_model"`
	CallerModels  map[string]string `json:"caller_models"`
}

func modelDefaultsOf(cfg *config.Config) modelDefaultsResponse {
	return modelDefaultsResponse{SchemaVersion: 1, DefaultModel: cfg.DefaultModel, CallerModels: map[string]string{}}
}

func cmdModels(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if len(args) > 0 {
		switch args[0] {
		case "default":
			return cmdModelDefaults(ctx, args[1:], stdout, stderr)
		case "account":
			return cmdModelAccount(ctx, args[1:], stdin, stdout, stderr)
		case "gateway":
			return cmdModelGateway(args[1:], stdin, stdout, stderr)
		case "-h", "--help":
			fmt.Fprintln(stdout, modelsUsage)
			return 0
		}
	}
	var jsonOut, refresh bool
	for _, arg := range args {
		switch {
		case arg == "--json" && !jsonOut:
			jsonOut = true
		case arg == "--refresh" && !refresh:
			refresh = true
		default:
			return fail(stderr, errors.New(modelsUsage))
		}
	}
	cfg, err := readModelSettings()
	if err != nil {
		return fail(stderr, err)
	}
	catalog, err := readModelCatalog(ctx, cfg, refresh)
	if err != nil {
		return fail(stderr, err)
	}
	if jsonOut {
		return writeTaskJSON(stdout, stderr, struct {
			modelpool.Catalog
			DefaultModel string            `json:"default_model"`
			CallerModels map[string]string `json:"caller_models"`
		}{Catalog: catalog, DefaultModel: cfg.DefaultModel, CallerModels: modelDefaultsOf(cfg).CallerModels})
	}
	for _, model := range catalog.Models {
		fmt.Fprintf(stdout, "%s\t%s\t%d/%d available\n", model.ID, model.Name, model.Available, model.Providers)
	}
	if len(catalog.Models) == 0 {
		fmt.Fprintln(stdout, "No models published by configured accounts")
	}
	for _, provider := range catalog.Providers {
		if provider.Reason != "" {
			fmt.Fprintf(stderr, "%s: %s\n", provider.ID, provider.Reason)
		}
	}
	return 0
}

func readModelSettings() (*config.Config, error) {
	path := config.Path()
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return &config.Config{}, nil
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, errConfigUnreadable
	}
	return cfg, nil
}

func readModelCatalog(ctx context.Context, cfg *config.Config, refresh bool) (modelpool.Catalog, error) {
	dir, err := os.Getwd()
	if err != nil {
		return modelpool.Catalog{}, errors.New("could not determine the current working directory")
	}
	return modelpool.Discover(ctx, config.Path(), cfg, dir, refresh)
}

func cmdModelDefaults(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var caller, model string
	var clear, jsonOut bool
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--caller" && caller == "" && i+1 < len(args):
			i++
			var err error
			caller, err = config.NormalizeCallerDefaultKey(args[i])
			if err != nil {
				return fail(stderr, err)
			}
		case arg == "--clear" && !clear:
			clear = true
		case arg == "--json" && !jsonOut:
			jsonOut = true
		case !strings.HasPrefix(arg, "-") && arg != "" && model == "":
			model = arg
		default:
			return fail(stderr, errors.New(modelsUsage))
		}
	}
	if caller != "" && (model != "" || clear) {
		return fail(stderr, errors.New("model defaults are global; omit --caller when changing the default model"))
	}
	if model != "" && clear {
		return fail(stderr, errors.New("choose a model or pass --clear"))
	}
	cfg, err := readModelSettings()
	if err != nil {
		return fail(stderr, err)
	}
	if model != "" {
		if err := config.ValidateModelID(model); err != nil {
			return fail(stderr, err)
		}
		catalog, err := readModelCatalog(ctx, cfg, false)
		if err != nil {
			return fail(stderr, err)
		}
		choice, err := catalog.Model(model)
		if err != nil {
			return fail(stderr, err)
		}
		model = choice.ID
	}
	if model != "" || clear {
		if err := config.SetModelDefault(config.Path(), "", model); err != nil {
			return fail(stderr, err)
		}
		cfg, err = readModelSettings()
		if err != nil {
			return fail(stderr, err)
		}
	}
	if jsonOut {
		return writeTaskJSON(stdout, stderr, modelDefaultsOf(cfg))
	}
	fmt.Fprintln(stdout, firstNonEmpty(cfg.DefaultModel, "(legacy default)"))
	return 0
}

func cmdModelGateway(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	jsonOut := slices.Contains(args, "--json")
	switch {
	case slices.Equal(args, []string{"save", "--json"}):
		req, err := readProfileRequest(stdin)
		if err == nil {
			err = saveModelGateway(req)
		}
		if err != nil {
			return fail(stderr, err)
		}
	case len(args) >= 2 && len(args) <= 3 &&
		(args[0] == "enable" || args[0] == "disable") && (len(args) == 2 || args[2] == "--json"):
		if err := config.SetGatewayAccountDisabled(config.Path(), args[1], args[0] == "disable"); err != nil {
			return fail(stderr, errors.New("gateway account status could not be changed"))
		}
	default:
		return fail(stderr, errors.New(modelsUsage))
	}
	if jsonOut {
		return writeTaskJSON(stdout, stderr, struct {
			OK bool `json:"ok"`
		}{OK: true})
	}
	fmt.Fprintln(stdout, "gateway account updated")
	return 0
}

func saveModelGateway(req profileSaveRequest) error {
	if !gatewayName.MatchString(req.Name) || req.Model != nil || req.Backend != nil || req.UseFor != nil ||
		req.Account != nil || req.CodexAccount != nil || req.Disabled != nil || req.ReasoningEffort != nil || req.ServiceTier != nil {
		return errors.New("invalid gateway account request")
	}
	cfg, err := readModelSettings()
	if err != nil {
		return err
	}
	p, exists := cfg.Profiles[req.Name]
	if exists == req.Create || exists && !p.IsClaudeGateway() {
		return errors.New("gateway account does not match the saved configuration")
	}
	mode := "preserve"
	if req.AuthMode != nil {
		mode = *req.AuthMode
	}
	if mode != "preserve" && mode != "token" && mode != "token_cmd" {
		return errors.New("gateway requires a token or a token command")
	}
	if req.BaseURL != nil && strings.TrimSpace(*req.BaseURL) != p.BaseURL && mode == "preserve" {
		return errors.New("provide a new credential when changing the gateway URL")
	}
	updated, err := applyProfileRequest(p, req)
	if err != nil {
		return safeSaveError(err)
	}
	u, err := url.Parse(updated.BaseURL)
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("gateway URL must be HTTP(S) and contain no user credentials")
	}
	if req.Create {
		updated.GatewayAccount = true
		for _, other := range cfg.Profiles {
			if updated.SameGatewayAccount(other) && other.Disabled {
				updated.Disabled = true
			}
		}
	}
	if !req.Create {
		if err := config.UpdateGatewayConnection(config.Path(), req.Name, p, updated); err != nil {
			return safeSaveError(err)
		}
		return nil
	}
	if err := config.SaveProfile(config.Path(), req.Name, updated, req.Create); err != nil {
		return safeSaveError(err)
	}
	return nil
}
