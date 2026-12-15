// Command fixture-app is a small web application for testing DART: a
// login page, a list of deployments with a form to create one, and a REST
// API over the same data, kept in a JSON file. Switches make its negative
// paths and waits deterministic: a quota, a startup delay and a fixed
// clock.
//
//	go build -o bin/fixture-app ./examples/fixture-app
//	FIXTURE_TOKEN=s3cret bin/fixture-app --data /tmp/fixture.json --max-deployments 1 --ready-after 3s
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// options are the command line's settings.
type options struct {
	listen           string
	data             string
	maxDeployments   int
	readyAfter       time.Duration
	clock            string
	token            string
	adminPassword    string
	disabledPassword string
}

func main() {
	if err := run(context.Background(), os.Args[1:], os.Getenv, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "fixture-app:", err)
		os.Exit(1)
	}
}

// parseOptions reads the flags, with the environment for the token and
// passwords when their flags are not given.
func parseOptions(args []string, getenv func(string) string, stderr io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet("fixture-app", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.listen, "listen", "127.0.0.1:8088", "address to listen on")
	fs.StringVar(&o.data, "data", "fixture-data.json", "the JSON file deployments are kept in")
	fs.IntVar(&o.maxDeployments, "max-deployments", 0, "the most deployments allowed (0: no limit)")
	fs.DurationVar(&o.readyAfter, "ready-after", 0, "how long /api/health answers 503 after start")
	fs.StringVar(&o.clock, "clock", "", "a fixed time, RFC 3339, for every created_at")
	fs.StringVar(&o.token, "token", "", "the API write token (default $FIXTURE_TOKEN)")
	fs.StringVar(&o.adminPassword, "admin-password", "", "the admin user's password (default $FIXTURE_ADMIN_PASSWORD)")
	fs.StringVar(&o.disabledPassword, "disabled-password", "", "the disabled user's password (default $FIXTURE_DISABLED_PASSWORD)")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() > 0 {
		return o, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if o.token == "" {
		o.token = getenv("FIXTURE_TOKEN")
	}
	if o.adminPassword == "" {
		o.adminPassword = getenv("FIXTURE_ADMIN_PASSWORD")
	}
	if o.disabledPassword == "" {
		o.disabledPassword = getenv("FIXTURE_DISABLED_PASSWORD")
	}
	if o.maxDeployments < 0 {
		return o, errors.New("--max-deployments must not be negative")
	}
	if o.readyAfter < 0 {
		return o, errors.New("--ready-after must not be negative")
	}
	if o.clock != "" {
		if _, err := time.Parse(time.RFC3339, o.clock); err != nil {
			return o, fmt.Errorf("--clock must be an RFC 3339 time: %w", err)
		}
	}
	return o, nil
}

// clockFunc is the clock the options ask for.
func (o options) clockFunc() func() time.Time {
	if o.clock == "" {
		return time.Now
	}
	fixed, _ := time.Parse(time.RFC3339, o.clock) // checked in parseOptions
	return func() time.Time { return fixed }
}

// run serves until ctx ends or the process gets SIGINT or SIGTERM.
func run(ctx context.Context, args []string, getenv func(string) string, stderr io.Writer) error {
	o, err := parseOptions(args, getenv, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	logger := log.New(stderr, "", log.LstdFlags)
	if o.token == "" {
		logger.Print("no --token or FIXTURE_TOKEN: every API write is refused")
	}
	store, err := OpenStore(o.data, o.maxDeployments, o.clockFunc())
	if err != nil {
		return err
	}
	app, err := NewApp(store, Config{
		Token:     o.token,
		Passwords: map[string]string{"admin": o.adminPassword, "disabled": o.disabledPassword},
		Disabled:  map[string]bool{"disabled": true},
		ReadyAt:   time.Now().Add(o.readyAfter),
		Logger:    logger,
	})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", o.listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: app, ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	logger.Printf("listening on %s, data in %s", ln.Addr(), o.data)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	logger.Print("shutting down")
	return srv.Shutdown(shutdown)
}
