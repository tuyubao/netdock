// Command netdock is the NetDock backend process entry point. It contains
// composition only; business rules live in internal packages.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"netdock/internal/bootstrap"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "admin" {
		runAdminCommand(os.Args[2:])
		return
	}

	configPath := flag.String("config", bootstrap.DefaultConfigPath, "path to the NetDock configuration file")
	flag.Parse()

	cfg, err := bootstrap.LoadConfigFrom(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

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
