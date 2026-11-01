// Command netdock is the NetDock backend process entry point. It contains
// composition only; business rules live in internal packages.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"netdock/internal/agent"
	"netdock/internal/bootstrap"
)

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "admin" {
		runAdminCommand(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "upgrade" {
		if len(args) < 2 || args[1] != "prepare" {
			fmt.Fprintln(os.Stderr, "usage: netdock upgrade prepare --config <path> --token-out <path>")
			os.Exit(2)
		}
		runUpgradePrepare(args[2:])
		return
	}
	mode := bootstrap.ModeStandalone
	if len(args) > 0 {
		switch args[0] {
		case "standalone":
			mode = bootstrap.ModeStandalone
			args = args[1:]
		case "control":
			mode = bootstrap.ModeControl
			args = args[1:]
		case "agent":
			runAgentCommand(args[1:])
			return
		}
	}

	fs := flag.NewFlagSet("netdock", flag.ContinueOnError)
	configPath := fs.String("config", bootstrap.DefaultConfigPath, "path to the NetDock configuration file")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	cfg, err := bootstrap.LoadConfigFrom(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	cfg.Mode = mode

	app, err := bootstrap.NewApp(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if err := app.Run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// runAgentCommand implements the Agent subcommands:
//
//	netdock agent enroll --config <path>
//	netdock agent run --config <path>
func runAgentCommand(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: netdock agent <enroll|run> --config <path>")
		os.Exit(2)
	}
	command := args[0]
	fs := flag.NewFlagSet("netdock agent "+command, flag.ContinueOnError)
	configPath := fs.String("config", "", "path to the Agent configuration file")
	if err := fs.Parse(args[1:]); err != nil {
		os.Exit(2)
	}
	if *configPath == "" {
		fmt.Fprintln(os.Stderr, "the --config flag is required")
		os.Exit(2)
	}
	cfg, err := agent.LoadConfig(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	switch command {
	case "enroll":
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		bundle, err := agent.Enroll(ctx, cfg)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stdout, "node %s enrolled; certificate serial %s expires %s\n",
			bundle.NodeID, bundle.Serial, time.UnixMilli(bundle.NotAfterMs).UTC().Format(time.RFC3339))
	case "run":
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		if err := agent.Run(ctx, cfg); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	default:
		fmt.Fprintln(os.Stderr, "usage: netdock agent <enroll|run> --config <path>")
		os.Exit(2)
	}
}
