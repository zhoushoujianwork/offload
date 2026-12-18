package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/modelpool"
)

func cmdModelAccount(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var id string
	var refresh bool
	var settings *modelpool.AccountSettings
	switch {
	case len(args) == 3 && args[0] == "catalog" && args[2] == "--json":
		id = args[1]
	case len(args) == 4 && args[0] == "catalog" && slices.Contains(args[2:], "--json") && slices.Contains(args[2:], "--refresh"):
		id, refresh = args[1], true
	case slices.Equal(args, []string{"save", "--json"}):
		request, err := io.ReadAll(io.LimitReader(stdin, modelpool.MaxAccountSettingsBytes+1))
		if err != nil || len(request) > modelpool.MaxAccountSettingsBytes {
			return fail(stderr, errors.New("invalid account model settings request"))
		}
		var patch struct {
			ID string `json:"id"`
			modelpool.AccountSettings
		}
		reader := json.NewDecoder(bytes.NewReader(request))
		reader.DisallowUnknownFields()
		if err := reader.Decode(&patch); err != nil || reader.Decode(new(any)) != io.EOF {
			return fail(stderr, errors.New("invalid account model settings request"))
		}
		id, settings = patch.ID, &patch.AccountSettings
	default:
		return fail(stderr, errors.New(modelsUsage))
	}
	cfg, err := readModelSettings()
	if err != nil {
		return fail(stderr, err)
	}
	dir, err := os.Getwd()
	if err != nil {
		return fail(stderr, errors.New("could not locate the working directory"))
	}
	var result modelpool.AccountModels
	if settings == nil {
		result, err = modelpool.ReadAccountModels(ctx, config.Path(), cfg, dir, id, refresh)
	} else {
		result, err = modelpool.SaveAccountModels(ctx, config.Path(), cfg, dir, id, *settings)
	}
	if err != nil {
		return fail(stderr, err)
	}
	return writeTaskJSON(stdout, stderr, result)
}
