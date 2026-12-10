package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/pkg/execution"
)

func cmdProfileModels(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 || len(args) > 2 || args[0] == "--json" || (len(args) == 2 && args[1] != "--json") {
		return fail(stderr, errors.New("usage: offload profile models <profile> [--json]"))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	list, err := execution.ListProfileModels(ctx, config.Path(), args[0])
	if err != nil {
		return fail(stderr, err)
	}
	if len(args) == 2 {
		if err := json.NewEncoder(stdout).Encode(list); err != nil {
			return fail(stderr, err)
		}
		return 0
	}
	if list.ConfiguredModel != "" {
		fmt.Fprintf(stdout, "Configured model: %s\n", list.ConfiguredModel)
	}
	if list.BackendDefault != "" {
		fmt.Fprintf(stdout, "Backend default: %s\n", list.BackendDefault)
	}
	if list.Status == "unavailable" {
		fmt.Fprintf(stdout, "Model catalog unavailable: %s\n", list.Reason)
	}
	for _, model := range list.Models {
		fmt.Fprintf(stdout, "%s\t%s\n", model.ID, model.Name)
	}
	return 0
}
