//go:build darwin || linux

// Command offload-model-service provides Anthropic API access over Unix IPC.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/zhoushoujianwork/offload/internal/managedmodel"
)

func main() {
	config := flag.String("config", "", "absolute path to the administrator-owned configuration")
	flag.Parse()
	if *config == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := managedmodel.Serve(ctx, *config); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
