package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	dockerbackend "github.com/pedantic79/update-docker-compose-projects/internal/docker"
	"github.com/pedantic79/update-docker-compose-projects/internal/updater"
	"golang.org/x/term"
)

const commandName = "update-docker-compose-projects"

const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

// helpText is the short summary printed by --help.
//
//go:embed help.txt
var helpText string

// agentHelpText is the full guide printed by --agent-help. Agents decide
// whether and how to run the command from this text alone, so keep it accurate
// when behavior changes.
//
//go:embed agent-help.txt
var agentHelpText string

type mode int

const (
	modeHelp mode = iota
	modeAgentHelp
	modeDryRun
	modeUpdate
)

type backendCloser interface {
	updater.Backend
	Close() error
}

type backendFactory func() (backendCloser, error)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// The first signal requests a graceful stop. Restore default signal
	// handling afterwards so a second signal terminates a stuck operation.
	context.AfterFunc(ctx, stop)
	code := runCommand(ctx, os.Args[1:], os.Stdout, os.Stderr, func() (backendCloser, error) {
		return dockerbackend.New()
	})
	stop()
	os.Exit(code)
}

func runCommand(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	factory backendFactory,
) int {
	// Parse before creating the backend so help and usage errors never contact
	// Docker or start an update.
	selected, err := parseArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%v\nRun '%s --help' for usage.\n", err, commandName)
		return exitUsage
	}
	switch selected {
	case modeHelp:
		return printHelp(stdout, stderr, helpText)
	case modeAgentHelp:
		return printHelp(stdout, stderr, agentHelpText)
	}

	backend, err := factory()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "initialize: %v\n", err)
		return exitFailure
	}

	reporter := newConsoleReporter(stdout, stderr)
	runErr := runUpdate(ctx, updater.New(backend, reporter), reporter, selected == modeDryRun)

	closeErr := backend.Close()
	if closeErr != nil {
		closeErr = fmt.Errorf("close Docker client: %w", closeErr)
	}
	if err := errors.Join(runErr, closeErr); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitFailure
	}
	return exitOK
}

func runUpdate(
	ctx context.Context,
	update *updater.Updater,
	reporter *consoleReporter,
	dryRun bool,
) error {
	if !dryRun {
		_, err := update.Run(ctx)
		return err
	}

	if err := reporter.DryRunStarted(); err != nil {
		return err
	}
	_, err := update.DryRun(ctx)
	return err
}

func printHelp(stdout, stderr io.Writer, text string) int {
	if err := writef(stdout, "stdout", "%s", text); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitFailure
	}
	return exitOK
}

// parseArgs accepts exactly one documented flag. Matching literally, rather
// than with the flag package, keeps forms such as --dry-run=false or a bare --
// from starting a real update: only an empty argument list does that.
func parseArgs(args []string) (mode, error) {
	if len(args) == 0 {
		return modeUpdate, nil
	}
	if len(args) > 1 {
		return modeHelp, fmt.Errorf("expected at most one flag, got %d arguments", len(args))
	}

	switch args[0] {
	case "-h", "--help":
		return modeHelp, nil
	case "--agent-help":
		return modeAgentHelp, nil
	case "--dry-run":
		return modeDryRun, nil
	default:
		return modeHelp, fmt.Errorf("unknown argument %q", args[0])
	}
}

const (
	ansiRed  = "31"
	ansiBlue = "34"
)

type consoleReporter struct {
	stdout      io.Writer
	stderr      io.Writer
	started     bool
	stdoutColor bool
	stderrColor bool
}

func newConsoleReporter(stdout, stderr io.Writer) *consoleReporter {
	return &consoleReporter{
		stdout:      stdout,
		stderr:      stderr,
		stdoutColor: supportsColor(stdout),
		stderrColor: supportsColor(stderr),
	}
}

func supportsColor(writer io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	file, ok := writer.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

// DryRunStarted states up front that the projects listed next are a preview.
func (r *consoleReporter) DryRunStarted() error {
	r.started = true
	return r.outf("Dry run: nothing will be changed.\n")
}

func (r *consoleReporter) ProjectStarted(project updater.ProjectRef) error {
	if r.started {
		if err := r.outf("\n"); err != nil {
			return err
		}
	}
	r.started = true
	status := project.Status
	if status == "" {
		status = "unknown"
	}
	return r.outf(
		"Name:%s, Status:%s\n",
		colorize(r.stdoutColor, ansiRed, project.Name),
		colorize(r.stdoutColor, ansiBlue, status),
	)
}

func (r *consoleReporter) ProjectFinished(project updater.ProjectResult) error {
	switch project.Status {
	case updater.ProjectSkipped:
		return r.errf(
			"skipping %s: %s\n",
			colorize(r.stderrColor, ansiRed, project.Name),
			project.Reason,
		)
	case updater.ProjectPlanned:
		return r.outf("would update: %s\n", strings.Join(project.Services, ", "))
	default:
		return nil
	}
}

func (r *consoleReporter) PruneStarted() error {
	if r.started {
		if err := r.outf("\n"); err != nil {
			return err
		}
	}
	return r.outf("%s\n", colorize(r.stdoutColor, ansiRed, "Pruning images..."))
}

func (r *consoleReporter) PruneFinished(err error) error {
	if err == nil {
		return r.outf("Pruned unused images.\n")
	}
	return nil
}

func (r *consoleReporter) outf(format string, args ...any) error {
	return writef(r.stdout, "stdout", format, args...)
}

func (r *consoleReporter) errf(format string, args ...any) error {
	return writef(r.stderr, "stderr", format, args...)
}

func writef(writer io.Writer, destination, format string, args ...any) error {
	if _, err := fmt.Fprintf(writer, format, args...); err != nil {
		return fmt.Errorf("write %s: %w", destination, err)
	}
	return nil
}

func colorize(enabled bool, code, value string) string {
	if !enabled {
		return value
	}
	return "\x1b[" + code + "m" + value + "\x1b[0m"
}
