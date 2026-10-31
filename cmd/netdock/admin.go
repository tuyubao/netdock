package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"

	"netdock/internal/auth"
	"netdock/internal/bootstrap"
	"netdock/internal/database"
	"netdock/internal/secret"
)

// runAdminCommand implements the one-time administrator bootstrap:
//
//	netdock admin create --username <name> [--config <path>]
//
// The password is never accepted from a flag or an environment variable. An
// interactive terminal uses hidden input (echo disabled); automation must
// pipe the password from a controlled secret source on standard input.
func runAdminCommand(args []string) {
	code := runAdmin(args, os.Stdin, os.Stdout, os.Stderr, stdinIsTerminal(), readHiddenPassword)
	if code != 0 {
		os.Exit(code)
	}
}

// runAdmin is the testable command body. It never prints or returns the
// password, and no error message contains it.
func runAdmin(args []string, stdin io.Reader, stdout, stderr io.Writer, terminal bool, hidden func() (string, error)) int {
	fs := flag.NewFlagSet("netdock admin", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", bootstrap.DefaultConfigPath, "path to the NetDock configuration file")
	username := fs.String("username", "", "administrator login name")
	if len(args) == 0 || args[0] != "create" {
		fmt.Fprintln(stderr, "usage: netdock admin create --username <name> [--config <path>] (password on stdin)")
		return 2
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: netdock admin create --username <name> [--config <path>] (password on stdin)")
		return 2
	}
	if strings.TrimSpace(*username) == "" {
		fmt.Fprintln(stderr, "the --username flag is required")
		return 2
	}

	password, err := readAdminPassword(stdin, terminal, hidden)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	cfg, err := bootstrap.LoadConfigFrom(*configPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	db, err := database.Open(database.Config{
		Path: cfg.DBPath(), MaxOpenConns: 1, MaxIdleConns: 1, BusyTimeoutMS: 5000,
	})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer func() { _ = db.Close() }()
	if err := database.Migrate(context.Background(), db); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	repo, err := auth.NewAdminRepository(db, secret.NewHasher())
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	admin, err := repo.Create(context.Background(), *username, password)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "administrator %s created: %s\n", admin.Username, admin.ID)
	return 0
}

// readAdminPassword reads the password from hidden terminal input or from a
// non-interactive pipe. It rejects empty, oversized, and NUL-containing
// input and enforces the shared minimum length before any hashing happens.
func readAdminPassword(stdin io.Reader, terminal bool, hidden func() (string, error)) (string, error) {
	var (
		password string
		err      error
	)
	if terminal {
		if hidden == nil {
			return "", errors.New("hidden password input is not available")
		}
		password, err = hidden()
		if err != nil {
			return "", errors.New("the password could not be read from the terminal")
		}
	} else {
		reader := bufio.NewReader(stdin)
		line, readErr := reader.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return "", errors.New("the password could not be read from standard input")
		}
		password = strings.TrimRight(line, "\r\n")
		if password == "" {
			return "", errors.New("no password was provided on standard input")
		}
	}
	if strings.ContainsRune(password, 0) {
		return "", errors.New("the password must not contain a NUL byte")
	}
	if len(password) < auth.MinPasswordLength {
		return "", fmt.Errorf("password must be at least %d bytes", auth.MinPasswordLength)
	}
	if len(password) > auth.MaxPasswordLength {
		return "", fmt.Errorf("password must be at most %d bytes", auth.MaxPasswordLength)
	}
	return password, nil
}

// readHiddenPassword prompts on stderr and reads the password with terminal
// echo disabled. The terminal state is always restored.
func readHiddenPassword() (string, error) {
	fd := int(os.Stdin.Fd())
	oldState, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return "", err
	}
	state := *oldState
	state.Lflag &^= unix.ECHO
	state.Lflag &^= unix.ICANON
	state.Cc[unix.VMIN] = 1
	state.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &state); err != nil {
		return "", err
	}
	defer func() {
		_ = unix.IoctlSetTermios(fd, unix.TCSETS, oldState)
		fmt.Fprintln(os.Stderr)
	}()
	fmt.Fprint(os.Stderr, "Password: ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// stdinIsTerminal reports whether standard input is an interactive terminal.
func stdinIsTerminal() bool {
	info, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
