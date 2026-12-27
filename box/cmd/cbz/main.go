package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/wdhongtw/manga/box"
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
	case "check":
		return runCheck(args[1:], stdout, stderr)
	case "pack":
		return runPack(args[1:], stdin, stdout, stderr)
	case "normalize":
		return runNormalize(args[1:], stdin, stdout, stderr)
	case "extract":
		return runExtract(args[1:], stdout, stderr)
	case "meta":
		return runMeta(args[1:], stdin, stdout, stderr)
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
	fmt.Fprint(w, `Usage: cbz <command> [options] [args...]

Commands:
  check <file.cbz>
      Verify whether a CBZ file is normalized (exit 0 = normalized, 1 = not normalized, 2 = error/usage).
  pack [-meta <file|->] [-override] [-strict] <src-dir> <dst.cbz>
      Pack a raw folder into a normalized CBZ.
  normalize [-meta <file|->] [-override] [-strict] <src.cbz> [dst.cbz]
      Normalize an ordinary CBZ (in place if dst.cbz is omitted).
  extract [-overwrite] <src.cbz> <dst-dir>
      Extract a normalized CBZ into a raw folder.
  meta read <path>
      Read raw ComicInfo.xml bytes from a folder or CBZ to stdout.
  meta write <normalized.cbz> [file|-]
      Update ComicInfo.xml in place on a normalized CBZ in O(K+C) time.
`)
}

func parseFlags(fs *flag.FlagSet, args []string) (done bool, code int) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return true, 0
		}
		return true, 2
	}
	return false, 0
}

func runCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if done, code := parseFlags(fs, args); done {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: cbz check <file.cbz>")
		return 2
	}
	z, err := box.OpenCbz(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	err = z.ValidateNormalized()
	if err == nil {
		fmt.Fprintln(stdout, "normalized")
		return 0
	}
	if errors.Is(err, box.ErrNotNormalized) {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stderr, err)
	return 2
}

func runPack(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pack", flag.ContinueOnError)
	fs.SetOutput(stderr)
	metaPath := fs.String("meta", "", "path to fallback ComicInfo.xml bytes ('-' for stdin)")
	override := fs.Bool("override", false, "override existing ComicInfo.xml with -meta bytes")
	strict := fs.Bool("strict", false, "fail if non-image files are encountered")
	if done, code := parseFlags(fs, args); done {
		return code
	}
	if fs.NArg() != 2 {
		fmt.Fprintln(stderr, "usage: cbz pack [-meta <file|->] [-override] [-strict] <src-dir> <dst.cbz>")
		return 2
	}

	fallback, err := readOptionalBytes(*metaPath, stdin)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	var opts []box.NormalizeOption
	if *override {
		opts = append(opts, box.WithOverrideMetadata())
	}
	if *strict {
		opts = append(opts, box.WithStrictImages())
	}

	folder, err := box.OpenRawFolder(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	out, err := folder.Normalize(fs.Arg(1), fallback, opts...)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, out.Path())
	return 0
}

func runNormalize(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("normalize", flag.ContinueOnError)
	fs.SetOutput(stderr)
	metaPath := fs.String("meta", "", "path to fallback ComicInfo.xml bytes ('-' for stdin)")
	override := fs.Bool("override", false, "override existing ComicInfo.xml with -meta bytes")
	strict := fs.Bool("strict", false, "fail if non-image files are encountered")
	if done, code := parseFlags(fs, args); done {
		return code
	}
	if fs.NArg() < 1 || fs.NArg() > 2 {
		fmt.Fprintln(stderr, "usage: cbz normalize [-meta <file|->] [-override] [-strict] <src.cbz> [dst.cbz]")
		return 2
	}
	src := fs.Arg(0)
	dst := src
	if fs.NArg() == 2 {
		dst = fs.Arg(1)
	}

	fallback, err := readOptionalBytes(*metaPath, stdin)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	var opts []box.NormalizeOption
	if *override {
		opts = append(opts, box.WithOverrideMetadata())
	}
	if *strict {
		opts = append(opts, box.WithStrictImages())
	}

	z, err := box.OpenCbz(src)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	out, err := z.Normalize(dst, fallback, opts...)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, out.Path())
	return 0
}

func runExtract(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("extract", flag.ContinueOnError)
	fs.SetOutput(stderr)
	overwrite := fs.Bool("overwrite", false, "allow extracting into an existing directory")
	if done, code := parseFlags(fs, args); done {
		return code
	}
	if fs.NArg() != 2 {
		fmt.Fprintln(stderr, "usage: cbz extract [-overwrite] <src.cbz> <dst-dir>")
		return 2
	}
	var opts []box.ExtractOption
	if *overwrite {
		opts = append(opts, box.WithOverwriteExtract())
	}
	n, err := box.OpenNormalizedCbz(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	folder, err := n.Extract(fs.Arg(1), opts...)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, folder.Path())
	return 0
}

func runMeta(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: cbz meta <read|write> ...")
		return 2
	}
	switch args[0] {
	case "read":
		fs := flag.NewFlagSet("meta read", flag.ContinueOnError)
		fs.SetOutput(stderr)
		if done, code := parseFlags(fs, args[1:]); done {
			return code
		}
		if fs.NArg() != 1 {
			fmt.Fprintln(stderr, "usage: cbz meta read <path>")
			return 2
		}
		target := fs.Arg(0)
		info, err := os.Stat(target)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		var data []byte
		if info.IsDir() {
			f, err := box.OpenRawFolder(target)
			if err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
			data, err = f.ReadMetadata()
			if err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
		} else {
			z, err := box.OpenCbz(target)
			if err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
			data, err = z.ReadMetadata()
			if err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
		}
		if _, err := stdout.Write(data); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0

	case "write":
		fs := flag.NewFlagSet("meta write", flag.ContinueOnError)
		fs.SetOutput(stderr)
		if done, code := parseFlags(fs, args[1:]); done {
			return code
		}
		if fs.NArg() < 1 || fs.NArg() > 2 {
			fmt.Fprintln(stderr, "usage: cbz meta write <normalized.cbz> [file|-]")
			return 2
		}
		src := "-"
		if fs.NArg() == 2 {
			src = fs.Arg(1)
			if src == "" {
				fmt.Fprintln(stderr, "error: metadata file path must not be empty (use '-' for stdin)")
				return 2
			}
		}
		n, err := box.OpenNormalizedCbz(fs.Arg(0))
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		data, err := readRequiredBytes(src, stdin)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if err := n.WriteMetadata(data); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0

	default:
		fmt.Fprintf(stderr, "unknown meta subcommand %q (expected read or write)\n", args[0])
		return 2
	}
}

func readOptionalBytes(path string, stdin io.Reader) ([]byte, error) {
	if path == "" {
		return nil, nil
	}
	return readRequiredBytes(path, stdin)
}

func readRequiredBytes(path string, stdin io.Reader) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(stdin)
	}
	return os.ReadFile(path)
}
