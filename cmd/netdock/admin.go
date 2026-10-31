package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"netdock/internal/auth"
	"netdock/internal/bootstrap"
	"netdock/internal/database"
	"netdock/internal/secret"
)

// runAdminCommand implements the one-time administrator bootstrap:
//
//	netdock admin create --username <name> [--config <path>]
//
// The password is read from standard input, never from a flag or an
// environment variable. An interactive terminal is refused so the password
// is never echoed; pipe it from a secret source instead.
func runAdminCommand(args []string) {
	fs := flag.NewFlagSet("netdock admin", flag.ExitOnError)
	configPath := fs.String("config", bootstrap.DefaultConfigPath, "path to the NetDock configuration file")
	username := fs.String("username", "", "administrator login name")
	_ = fs.Parse(args)
	if fs.NArg() != 1 || fs.Arg(0) != "create" {
		fmt.Fprintln(os.Stderr, "usage: netdock admin create --username <name> [--config <path>] (password on stdin)")
		os.Exit(2)
	}
	if strings.TrimSpace(*username) == "" {
		fmt.Fprintln(os.Stderr, "the --username flag is required")
		os.Exit(2)
	}
	info, err := os.Stdin.Stat()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if info.Mode()&os.ModeCharDevice != 0 {
		fmt.Fprintln(os.Stderr, "refusing to read a password from an interactive terminal; pipe it from a secret source")
		os.Exit(1)
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 1024), auth.MaxPasswordLength+2)
	if !scanner.Scan() {
		fmt.Fprintln(os.Stderr, "no password was provided on standard input")
		os.Exit(1)
	}
	password := strings.TrimRight(scanner.Text(), "\r\n")

	cfg, err := bootstrap.LoadConfigFrom(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	db, err := database.Open(database.Config{
		Path: cfg.DBPath(), MaxOpenConns: 1, MaxIdleConns: 1, BusyTimeoutMS: 5000,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer func() { _ = db.Close() }()
	if err := database.Migrate(context.Background(), db); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	repo, err := auth.NewAdminRepository(db, secret.NewHasher())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	admin, err := repo.Create(context.Background(), *username, password)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("administrator %s created: %s\n", admin.Username, admin.ID)
}
