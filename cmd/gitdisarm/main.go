// Command gitdisarm inspects a repository that arrived as files and prints
// every program git would run in it, each with the override that takes it away.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/polycratia/gitdisarm"
	"github.com/polycratia/gitdisarm/catalog"
)

const usageText = `gitdisarm lists every program a repository would make git run.

usage:
  gitdisarm [flags] [directory]

With no argument it inspects the current directory. Flags may stand before or
after the directory. Values are listed and never run.

exit status:
  0  trusted: everything was read and nothing found names a program, which is
     no claim about what the report lists as not decided
  1  armed: git would run a program, and the overrides printed prevent it
  2  untrusted: something could not be read, or no override provably wins
  3  usage error, or the report could not be written

flags:
`

const exitUsage = 3

func main() { os.Exit(run(os.Stdout, os.Stderr, os.Args[1:])) }

func run(out, errOut io.Writer, args []string) int {
	fs := flag.NewFlagSet("gitdisarm", flag.ContinueOnError)
	fs.SetOutput(errOut)
	asJSON := fs.Bool("json", false, "print the report as JSON")
	asSARIF := fs.Bool("sarif", false, "print the report as SARIF 2.1.0")
	fs.Usage = func() {
		fmt.Fprint(errOut, usageText)
		fs.PrintDefaults()
	}
	dirs, err := parseArgs(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return exitUsage
	}
	if *asJSON && *asSARIF {
		return fail(errOut, errors.New("-json and -sarif exclude each other"))
	}
	if len(dirs) > 1 {
		return fail(errOut, fmt.Errorf("one directory at a time, got %d", len(dirs)))
	}
	dir := "."
	if len(dirs) == 1 {
		dir = dirs[0]
	}

	r, err := gitdisarm.Inspect(dir)
	if err != nil {
		return fail(errOut, err)
	}
	write := writeText
	switch {
	case *asJSON:
		write = writeJSON
	case *asSARIF:
		write = gitdisarm.Report.WriteSARIF
	}
	if err := write(r, out); err != nil {
		return fail(errOut, err)
	}
	return r.Verdict.ExitCode()
}

func fail(errOut io.Writer, err error) int {
	fmt.Fprintf(errOut, "gitdisarm: %v\n", err)
	return exitUsage
}

// parseArgs reads flags on either side of the positional arguments, where the
// flag package stops at the first of those. Everything after a -- is
// positional.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return positional, nil
		}
		if read := len(args) - len(rest); read > 0 && args[read-1] == "--" {
			return append(positional, rest...), nil
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
}

func writeJSON(r gitdisarm.Report, w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func writeText(r gitdisarm.Report, w io.Writer) error {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s: %s\n", visible(r.Dir), r.Verdict)

	if len(r.Problems) > 0 {
		fmt.Fprint(&b, "\nWhy it is untrusted:\n\n")
		for _, p := range r.Problems {
			fmt.Fprintf(&b, "  %s\n", visible(p))
		}
	}

	if len(r.Findings) > 0 {
		fmt.Fprint(&b, "\nPrograms git would run:\n\n")
		tw := tabwriter.NewWriter(&b, 0, 8, 2, ' ', 0)
		fmt.Fprintln(tw, "  FAMILY\tKEY\tVALUE\tWHERE\tDISARM")
		for _, f := range r.Findings {
			value, where := "-", visible(relative(r.Dir, f.File))
			if f.Line > 0 {
				value = fmt.Sprintf("%q", f.Value)
				where = fmt.Sprintf("%s:%d", where, f.Line)
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\n", f.Family, visible(f.Key), value, where, visible(f.Disarm))
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}

	if len(r.Embedded) > 0 {
		fmt.Fprint(&b, "\nBare repositories in the work tree, which git discovery would open:\n\n")
		for _, e := range r.Embedded {
			fmt.Fprintf(&b, "  %s\n", visible(e.Path))
			if e.Unread != "" {
				fmt.Fprintf(&b, "    its programs could not be listed: %s\n", visible(e.Unread))
			}
		}
	}

	switch r.Verdict {
	case gitdisarm.Armed:
		writeOverrides(&b, r)
	case gitdisarm.Untrusted:
		fmt.Fprint(&b, "\nNo set of overrides can be trusted here. Take the repository in with\ngit clone --no-local and work in the clone instead.\n")
	}

	if len(r.Undecided) > 0 {
		fmt.Fprint(&b, "\nKeys the catalog has no verdict for:\n\n")
		for _, key := range r.Undecided {
			fmt.Fprintf(&b, "  %s\n", visible(key))
		}
	}

	fmt.Fprintf(&b, "\nNot decided by catalog version %d, read from git %s, and still able to end in\na program being run:\n\n",
		catalog.Version, catalog.DocumentedAgainst)
	for _, g := range catalog.NotCovered {
		fmt.Fprintf(&b, "  %s — %s\n", g.Name, g.Why)
	}

	_, err := b.WriteTo(w)
	return err
}

// writeOverrides prints every override once, those of git apart from the
// options only a command of its own honours.
func writeOverrides(w io.Writer, r gitdisarm.Report) {
	var config, options []string
	seen := map[string]bool{}
	add := func(disarm string) {
		if seen[disarm] {
			return
		}
		seen[disarm] = true
		if strings.HasPrefix(disarm, "-c ") {
			config = append(config, visible(disarm))
		} else {
			options = append(options, visible(disarm))
		}
	}
	for _, f := range r.Findings {
		add(f.Disarm)
	}
	for _, e := range r.Embedded {
		add(e.Disarm)
	}
	if len(config) > 0 {
		fmt.Fprintf(w, "\nRun git with every override at once:\n\n  git %s <command>\n", strings.Join(config, " "))
	}
	if len(options) > 0 {
		fmt.Fprintf(w, "\nThese belong to the command that honours them rather than to git:\n\n  %s\n", strings.Join(options, " "))
	}
}

// relative names a file as it sits in the checkout, or by its own path when it
// lies outside.
func relative(dir, file string) string {
	rel, err := filepath.Rel(dir, file)
	if err != nil || !filepath.IsLocal(rel) {
		return file
	}
	return rel
}

// visible replaces what a terminal would act on rather than show, so that a
// name the repository chose cannot erase or reorder the report around it.
func visible(s string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsPrint(c) {
			return c
		}
		return unicode.ReplacementChar
	}, s)
}
