/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

// Command nl6-e2e drives a running nl6 over REST from a declarative YAML test
// file and records what the fleet sent, so a collector can be checked against
// it afterwards. It never predicts a send: expectations come from the send
// journal of the simulator.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Version is stamped at build time via -ldflags "-X main.Version=..."; "dev"
// for a plain go build.
var Version = "dev"

const usage = `usage: nl6-e2e [-version] <command> [args]

commands:
  flags <test.yml>   print the nl6 start flags the test file requires
  run <test.yml> [--nl6 URL] [--out PATH] [--reuse] [--keep]
                     run the test against a running nl6 and write the expected file
  schema             print the JSON Schema of the expected file
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the whole command behind a testable seam. It returns the exit code.
func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("nl6-e2e", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = fmt.Fprint(stderr, usage) }
	showVersion := fs.Bool("version", false, "print the nl6-e2e version and exit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *showVersion {
		_, _ = fmt.Fprintln(stdout, Version)
		return 0
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return 2
	}
	switch cmd, rest := fs.Arg(0), fs.Args()[1:]; cmd {
	case "flags":
		return runFlags(rest, stdout, stderr)
	case "run":
		return runRun(rest, stdout, stderr)
	case "schema":
		_, _ = stdout.Write(expectedSchema)
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "nl6-e2e: unknown command %q\n", cmd)
		fs.Usage()
		return 2
	}
}

// runFlags prints the start flags of a test file on one line, ready to paste
// after the nl6 command: a flag a shell would not read as one word is quoted.
func runFlags(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		_, _ = fmt.Fprintln(stderr, "usage: nl6-e2e flags <test.yml>")
		return 2
	}
	t, err := LoadTestFile(args[0])
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "nl6-e2e: %v\n", err)
		return 2
	}
	words := t.StartArgs()
	for i, w := range words {
		words[i] = shellQuote(w)
	}
	_, _ = fmt.Fprintln(stdout, strings.Join(words, " "))
	return 0
}

// shellPlain matches a word a POSIX shell reads as itself.
var shellPlain = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellQuote returns s written as one word of a POSIX shell command line.
func shellQuote(s string) string {
	if shellPlain.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// runRun runs a test file against a live nl6 until it ends or SIGINT or
// SIGTERM arrives, and prints a summary line on success. The flags may come
// before or after the file. Exit 1 is a failed run, 2 a usage error, a test
// file that does not load or an --out that cannot be written.
func runRun(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("nl6-e2e run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	nl6URL := fs.String("nl6", "http://127.0.0.1:8080", "base URL of the nl6 REST API")
	out := fs.String("out", "expected.json", "path of the expected file to write")
	var opts runOptions
	fs.BoolVar(&opts.Reuse, "reuse", false, "run on a fleet that already holds devices, and leave them; "+
		"cleanup deletes every device that appeared during the run, so nothing else may create devices on this nl6 while the run is in progress")
	fs.BoolVar(&opts.Keep, "keep", false, "leave the devices this run created")
	// The flags may come before and after the file, so they parse twice.
	parse := func(args []string) (exit int, ok bool) {
		switch err := fs.Parse(args); {
		case errors.Is(err, flag.ErrHelp):
			return 0, false
		case err != nil:
			return 2, false
		}
		return 0, true
	}
	if exit, ok := parse(args); !ok {
		return exit
	}
	path := fs.Arg(0)
	if fs.NArg() > 0 {
		if exit, ok := parse(fs.Args()[1:]); !ok {
			return exit
		}
	}
	if path == "" || fs.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "usage: nl6-e2e run <test.yml> [--nl6 URL] [--out PATH] [--reuse] [--keep]")
		return 2
	}
	tf, err := LoadTestFile(path)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "nl6-e2e: %v\n", err)
		return 2
	}
	if err := checkWritable(*out); err != nil {
		_, _ = fmt.Fprintf(stderr, "nl6-e2e: cannot write %s: %v\n", *out, err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The first signal cancels the run, and cleanup then takes as long as the
	// fleet is large. Releasing the handler at once lets a second signal end
	// the process.
	context.AfterFunc(ctx, stop)
	res, err := execute(ctx, NewClient(*nl6URL), tf, opts, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "nl6-e2e: %s\n", failureText(err))
		return 1
	}
	if err := writeExpected(*out, res, tf); err != nil {
		_, _ = fmt.Fprintf(stderr, "nl6-e2e: write %s: %v\n", *out, err)
		return 1
	}
	devices := map[string]bool{}
	for _, r := range res.Rows {
		devices[r.Device] = true
	}
	_, _ = fmt.Fprintf(stdout, "nl6-e2e: %d rows from %d devices in %s, wrote %s\n",
		len(res.Rows), len(devices), res.EndedAt.Sub(res.StartedAt).Round(time.Millisecond), *out)
	return 0
}

// failureText is the message of a failed run. A part that the interrupt
// caused reads "interrupted", not "step 5 (settle): context canceled", and
// every other part, such as a cleanup failure after the interrupt, stays.
func failureText(err error) string {
	parts := []error{err}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		parts = joined.Unwrap()
	}
	var lines []string
	for _, p := range parts {
		if errors.Is(p, context.Canceled) {
			lines = append(lines, "interrupted")
		} else {
			lines = append(lines, p.Error())
		}
	}
	return strings.Join(lines, "\n")
}
