// Command halfdone crashes an app after every permanent step of an action and reports what each crash leaves behind.
package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/nasserwahbeh/halfdone/internal/config"
	"github.com/nasserwahbeh/halfdone/internal/experiment"
	"github.com/nasserwahbeh/halfdone/internal/report"
)

const (
	exitRecovered = 0
	exitDamaged   = 1
	exitUnusable  = 2

	defaultConfigPath = "halfdone.yaml"
	newFileMode       = 0o644

	usage = `Halfdone pulls the plug on your app after every permanent step of an action,
then checks that a retry puts everything right.

Usage:
  halfdone init               write a halfdone.yaml to fill in
  halfdone run [flags]        run the experiment it describes
  halfdone version            print the version

Flags for run:
  -config path    the file to read (default halfdone.yaml)
  -html path      also write a report to open in a browser
  -json path      also write a report for other programs

Exit codes:
  0  the app recovered from every crash
  1  at least one crash left something wrong
  2  the experiment, or part of it, could not be done
`
)

//go:embed starter.yaml
var starterConfig []byte

type runOptions struct {
	configPath string
	htmlPath   string
	jsonPath   string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	exitCode := dispatch(ctx, os.Args[1:])

	stop()
	os.Exit(exitCode)
}

func dispatch(ctx context.Context, arguments []string) int {
	if len(arguments) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return exitUnusable
	}

	switch arguments[0] {
	case "init":
		return reportFailure(writeStarterConfig(defaultConfigPath))
	case "run":
		return conductExperiment(ctx, arguments[1:])
	case "version":
		fmt.Println("halfdone", readVersion())
		return exitRecovered
	case "help", "-h", "-help", "--help":
		fmt.Print(usage)
		return exitRecovered
	default:
		fmt.Fprintf(os.Stderr, "halfdone has no command %q\n\n%s", arguments[0], usage)
		return exitUnusable
	}
}

func conductExperiment(ctx context.Context, arguments []string) int {
	options, err := parseRunOptions(arguments)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Print(usage)
		return exitRecovered
	}

	if err != nil {
		return reportFailure(err)
	}

	settings, err := config.Load(options.configPath)
	if err != nil {
		return reportFailure(err)
	}

	terminal := report.NewTerminal(os.Stdout, canShowColor(os.Stdout))

	findings, err := experiment.Conduct(ctx, settings, terminal)
	if err != nil {
		return reportFailure(err)
	}

	terminal.PrintVerdict(findings)

	if err := errors.Join(
		writeReport(options.htmlPath, findings, report.WriteHTML),
		writeReport(options.jsonPath, findings, report.WriteJSON),
	); err != nil {
		return reportFailure(err)
	}

	if findings.CountFailures() > 0 {
		return exitDamaged
	}

	if findings.CountUnreached() > 0 {
		return exitUnusable
	}

	return exitRecovered
}

func parseRunOptions(arguments []string) (runOptions, error) {
	var options runOptions

	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&options.configPath, "config", defaultConfigPath, "")
	flags.StringVar(&options.htmlPath, "html", "", "")
	flags.StringVar(&options.jsonPath, "json", "", "")

	if err := flags.Parse(arguments); err != nil {
		return runOptions{}, err
	}

	if flags.NArg() > 0 {
		return runOptions{}, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}

	return options, nil
}

func writeReport(
	path string, findings experiment.Findings, write func(io.Writer, experiment.Findings) error,
) (err error) {
	if path == "" {
		return nil
	}

	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create report: %w", err)
	}
	defer func() { err = errors.Join(err, file.Close()) }()

	return write(file, findings)
}

func writeStarterConfig(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, newFileMode)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%s already exists", path)
	}

	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}

	_, err = file.Write(starterConfig)
	if err := errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}

	fmt.Printf("Wrote %s. Fill it in, then run: halfdone run\n", path)

	return nil
}

func reportFailure(err error) int {
	if err == nil {
		return exitRecovered
	}

	fmt.Fprintln(os.Stderr, "halfdone:", err)

	return exitUnusable
}

func canShowColor(file *os.File) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}

	details, err := file.Stat()

	return err == nil && details.Mode()&os.ModeCharDevice != 0
}

func readVersion() string {
	build, isAvailable := debug.ReadBuildInfo()
	if !isAvailable {
		return "(unknown)"
	}

	return build.Main.Version
}
