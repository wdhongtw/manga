package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/wdhongtw/manga/info"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}

	switch args[0] {
	case "fmt":
		return runFmt(args[1:], stdin, stdout, stderr)
	case "validate":
		return runValidate(args[1:], stdin, stdout, stderr)
	case "inspect":
		return runInspect(args[1:], stdin, stdout, stderr)
	case "-h", "--help", "help":
		printUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: comicinfo <command> [options] [file|-]

Commands:
  fmt [-preserve-unknown] [file|-]
      Leniently parse ComicInfo.xml and write strict canonical v2.1 XML to stdout.
  validate [-strict-warnings] [file|-]
      Parse ComicInfo.xml and verify well-formedness (add -strict-warnings to also
      fail on out-of-order tags, casing/duplicate/downgrade warnings).
      Exit codes: 0 = valid, 1 = invalid/error, 2 = usage error.
  inspect [file|-]
      Parse ComicInfo.xml and emit structured JSON (fields, unknown tag names, warnings).
`)
}

func parseFlags(fs *flag.FlagSet, args []string, stdout, stderr io.Writer) (done bool, code int) {
	var errBuf bytes.Buffer
	fs.SetOutput(&errBuf)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stdout)
			fs.Usage()
			return true, 0
		}
		_, _ = stderr.Write(errBuf.Bytes())
		return true, 2
	}
	return false, 0
}

func readInput(args []string, stdin io.Reader) ([]byte, int, error) {
	if len(args) > 1 {
		return nil, 2, errors.New("expected at most one input file argument")
	}
	if len(args) == 0 || args[0] == "-" {
		if stdin == nil {
			return nil, 1, errors.New("stdin reader is nil")
		}
		data, err := io.ReadAll(stdin)
		return data, 1, err
	}
	if args[0] == "" {
		return nil, 2, errors.New("input file path must not be empty (use '-' for stdin)")
	}
	data, err := os.ReadFile(args[0])
	return data, 1, err
}

func runFmt(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("fmt", flag.ContinueOnError)
	preserveUnknown := fs.Bool("preserve-unknown", false, "preserve out-of-subset XML elements in output")
	if done, code := parseFlags(fs, args, stdout, stderr); done {
		return code
	}

	raw, errCode, err := readInput(fs.Args(), stdin)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return errCode
	}
	ci, warnings, err := info.Parse(raw)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	for _, w := range warnings {
		fmt.Fprintf(stderr, "warning: %s\n", w)
	}

	var opts []info.MarshalOption
	if *preserveUnknown {
		opts = append(opts, info.WithPreserveUnknown())
	}
	out, err := info.Marshal(ci, opts...)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if _, err := stdout.Write(out); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func runValidate(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	strictWarnings := fs.Bool("strict-warnings", false, "treat parse warnings as validation failure")
	if done, code := parseFlags(fs, args, stdout, stderr); done {
		return code
	}

	raw, errCode, err := readInput(fs.Args(), stdin)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return errCode
	}
	ci, warnings, err := info.Parse(raw)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	for _, w := range warnings {
		fmt.Fprintf(stderr, "warning: %s\n", w)
	}
	if err := ci.Validate(); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if *strictWarnings && len(warnings) > 0 {
		fmt.Fprintf(stderr, "validation failed: %d warning(s) under -strict-warnings\n", len(warnings))
		return 1
	}
	if _, err := fmt.Fprintln(stdout, "valid"); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

type inspectOutput struct {
	Info     *info.ComicInfo `json:"info"`
	Unknown  []string        `json:"unknown,omitempty"`
	Warnings []info.Warning  `json:"warnings,omitempty"`
}

func runInspect(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	if done, code := parseFlags(fs, args, stdout, stderr); done {
		return code
	}

	raw, errCode, err := readInput(fs.Args(), stdin)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return errCode
	}
	ci, warnings, err := info.Parse(raw)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	unknownNames := make([]string, 0, len(ci.Unknown))
	for _, u := range ci.Unknown {
		if u.Space != "" {
			unknownNames = append(unknownNames, "{"+u.Space+"}"+u.Local)
		} else {
			unknownNames = append(unknownNames, u.Local)
		}
	}

	// Copy ComicInfo without raw Unknown payloads so inspect JSON stays readable.
	cleanInfo := *ci
	cleanInfo.Unknown = nil

	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(inspectOutput{
		Info:     &cleanInfo,
		Unknown:  unknownNames,
		Warnings: warnings,
	}); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
