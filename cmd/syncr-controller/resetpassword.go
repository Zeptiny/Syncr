package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/Zeptiny/Syncr/internal/adapters/password"
	"github.com/Zeptiny/Syncr/internal/adapters/postgres"
	"github.com/Zeptiny/Syncr/internal/app/users"
	controllerconfig "github.com/Zeptiny/Syncr/internal/controller/config"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/platform/clock"
	"github.com/Zeptiny/Syncr/internal/platform/config"
)

// resetPasswordCommand is the subcommand that resets a password on the
// controller's host.
const resetPasswordCommand = "reset-password"

// maxPasswordLine bounds what -password-stdin reads.
const maxPasswordLine = 4096

// resetPassword runs "syncr-controller reset-password": it sets a new
// password for a user directly in the database, for an administrator who
// cannot sign in any more. It takes no controller lock and does not migrate
// the database, so it runs beside the controller (docker compose exec).
func resetPassword(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, lookupEnv config.LookupEnv) error {
	fs := flag.NewFlagSet(name+" "+resetPasswordCommand, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to the YAML config file (default $"+config.PathEnv+"; optional)")
	username := fs.String("username", "", "the user whose password to reset (default: the administrator, when there is only one)")
	fromStdin := fs.Bool("password-stdin", false, "read the new password from the first line of standard input instead of making one up")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "%s %s: unexpected arguments: %q\n", name, resetPasswordCommand, fs.Args())
		return errUsage
	}
	cfg, err := loadConfig(*configPath, lookupEnv)
	if err != nil {
		return err
	}
	switch {
	case cfg.Dev.MemoryStore:
		return errors.New("dev.memory_store is on: its users live in the running controller and cannot be changed from here")
	case cfg.Database.URL == "":
		return errors.New("database.url (SYNCR_DATABASE_URL) is not set: run this with the controller's own configuration")
	}
	newPassword := ""
	if *fromStdin {
		if newPassword, err = readPassword(stdin); err != nil {
			return err
		}
	}
	pcfg := postgres.DefaultConfig()
	pcfg.URL, pcfg.ConnectTimeout = cfg.Database.URL, cfg.Database.ConnectTimeout
	pg, err := postgres.Open(ctx, pcfg)
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}
	defer pg.Close()
	hasher, err := password.New(password.Config{})
	if err != nil {
		return err
	}
	r := users.Recovery{Users: pg, Sessions: pg, Hasher: hasher, Clock: clock.System{}, Random: rand.Reader}
	return recoverUser(ctx, r, *username, newPassword, stdout)
}

// recoverUser resets the password and says what happened. The password is
// printed only when it was made up here.
func recoverUser(ctx context.Context, r users.Recovery, username, newPassword string, stdout io.Writer) error {
	u, set, err := r.ResetPassword(ctx, username, newPassword)
	if err != nil {
		return err
	}
	var b strings.Builder
	what := "user"
	if u.Role == domain.RoleAdmin {
		what = "administrator"
	}
	fmt.Fprintf(&b, "The password of the %s %q was reset, and their sessions were ended. Their API tokens keep working.\n", what, u.Username)
	if u.Disabled() {
		b.WriteString("The account is disabled: an administrator must enable it before it can sign in.\n")
	}
	if newPassword == "" {
		fmt.Fprintf(&b, "\nNew password: %s\n\nSign in with it, then choose your own under Settings.\n", set)
	}
	_, err = io.WriteString(stdout, b.String())
	return err
}

// readPassword returns the first line of r without its line break.
func readPassword(r io.Reader) (string, error) {
	line, err := bufio.NewReader(io.LimitReader(r, maxPasswordLine)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read the password from standard input: %w", err)
	}
	line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	if line == "" {
		return "", errors.New("read the password from standard input: it is empty")
	}
	return line, nil
}

// loadConfig reads the configuration file at path (default: the one the
// environment names) and applies the environment.
func loadConfig(path string, lookupEnv config.LookupEnv) (controllerconfig.Config, error) {
	if path == "" {
		path, _ = lookupEnv(config.PathEnv)
	}
	cfg := controllerconfig.Default()
	err := config.Load(path, lookupEnv, &cfg)
	return cfg, err
}
