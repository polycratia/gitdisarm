// Package gitdisarm answers in one call what a repository that arrived as files
// would make git run: it resolves the checkout, loads its configuration,
// classifies every key, reads the attributes and looks for embedded bare
// repositories, and settles on one verdict.
package gitdisarm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/polycratia/gitdisarm/catalog"
	"github.com/polycratia/gitdisarm/disarm"
	"github.com/polycratia/gitdisarm/gitattr"
	"github.com/polycratia/gitdisarm/gitconfig"
	"github.com/polycratia/gitdisarm/repo"
)

// Verdict is the one-word answer for a directory.
type Verdict string

const (
	// Trusted means everything was read and nothing found names a program. It
	// is no claim about what Report.Undecided and catalog.NotCovered list.
	Trusted Verdict = "trusted"
	// Armed means git would run a program the repository names, and overrides
	// keep it from doing so.
	Armed Verdict = "armed"
	// Untrusted means something could not be read, or no override provably
	// wins, so the repository should be ingested rather than worked in.
	Untrusted Verdict = "untrusted"
)

// ExitCode is the process status that stands for the verdict: 0 for trusted, 1
// for armed and 2 for anything else.
func (v Verdict) ExitCode() int {
	switch v {
	case Trusted:
		return 0
	case Armed:
		return 1
	default:
		return 2
	}
}

// Report is everything Inspect found in one directory.
type Report struct {
	// Verdict is what the rest of the report amounts to.
	Verdict Verdict `json:"verdict"`
	// Dir is the checkout root, with its symlinks resolved when it could be
	// resolved at all.
	Dir string `json:"dir"`
	// Problems say why the directory is untrusted, empty when it is not.
	Problems []string `json:"problems,omitempty"`
	// Findings are the programs git would run, the checkout's own first.
	Findings []Finding `json:"findings,omitempty"`
	// Embedded are the bare repositories sitting in the work tree.
	Embedded []Embedded `json:"embedded,omitempty"`
	// Undecided are the keys the catalog has no verdict for.
	Undecided []string `json:"undecided,omitempty"`
}

// Finding is one program git would run.
type Finding struct {
	// Family is the catalog family of the mechanism that runs it.
	Family catalog.Family `json:"family"`
	// Key is the full configuration key, or hooks/<name> for an executable in
	// the hooks directory.
	Key string `json:"key"`
	// Value is what the configuration sets the key to, empty for a hook.
	Value string `json:"value,omitempty"`
	// File is the file that declares the key, or the hook itself.
	File string `json:"file"`
	// Line is where File declares the key, zero for a hook.
	Line int `json:"line,omitempty"`
	// Reason says what git runs.
	Reason string `json:"reason"`
	// Disarm is the override that neutralizes it.
	Disarm string `json:"disarm"`
	// Files are the existing files the attributes bind a driver to. A driver
	// bound to none is still a finding: attributes outside the checkout, or
	// the next branch switch, can bind it.
	Files []string `json:"files,omitempty"`
}

// Embedded is one bare repository inside the work tree. Its presence alone arms
// the checkout, because git run from inside it would open it.
type Embedded struct {
	// Path is where it sits in the work tree.
	Path string `json:"path"`
	// Unread says why its programs could not be listed, empty when they were.
	Unread string `json:"unread,omitempty"`
	// Disarm is the override that makes git refuse to open it.
	Disarm string `json:"disarm"`
}

// Inspect reads the checkout at dir and reports what git would run in it. What
// cannot be read makes the verdict untrusted; an error is returned only when
// dir itself is not a directory that can be looked at.
func Inspect(dir string) (Report, error) {
	st, err := os.Stat(dir)
	if err != nil {
		return Report{}, err
	}
	if !st.IsDir() {
		return Report{}, fmt.Errorf("%s: not a directory", dir)
	}

	r := Report{Dir: dir}
	l, err := repo.Resolve(dir)
	if err != nil {
		r.problem(err)
		found, err := repo.EmbeddedBare(dir)
		r.addEmbedded(found, err)
		return r.decided(), nil
	}
	r.Dir = l.Root

	// A linked worktree shares the configuration of its common directory. Its
	// conditional includes are not decided from there, but any include already
	// makes the verdict untrusted.
	read := disarm.Read(l.CommonDir, l.Worktree)
	if _, err := disarm.DisarmEnv(read); err != nil {
		r.problem(err)
	}
	r.classify(read.Entries)
	for _, e := range read.Entries {
		if gap, ok := gapFor(e); ok {
			r.problem(fmt.Errorf("%s:%d: %s has no override: %s", e.File, e.Line, catalog.Name(e), gap.Why))
		}
	}
	if err := r.addHooks(l, read.Entries); err != nil {
		r.problem(err)
	}

	if read.Err == nil {
		if err := r.bind(l, read.Entries); err != nil {
			r.problem(err)
		}
	}

	found, err := l.EmbeddedBare()
	r.addEmbedded(found, err)
	return r.decided(), nil
}

func (r *Report) problem(err error) {
	r.Problems = append(r.Problems, err.Error())
}

func (r Report) decided() Report {
	switch {
	case len(r.Problems) > 0:
		r.Verdict = Untrusted
	case len(r.Findings) > 0 || len(r.Embedded) > 0:
		r.Verdict = Armed
	default:
		r.Verdict = Trusted
	}
	return r
}

func (r *Report) classify(entries []gitconfig.Entry) {
	for _, f := range catalog.ClassifyAll(entries) {
		switch f.Class {
		case catalog.Executes:
			r.Findings = append(r.Findings, Finding{
				Family: f.Family,
				Key:    catalog.Name(f.Entry),
				Value:  f.Entry.Value,
				File:   f.Entry.File,
				Line:   f.Entry.Line,
				Reason: f.Reason,
				Disarm: f.Disarm,
			})
		case catalog.Unknown:
			r.Undecided = append(r.Undecided, catalog.Name(f.Entry))
		}
	}
}

func (r *Report) addHooks(l *repo.Layout, entries []gitconfig.Entry) error {
	h, err := l.Hooks(entries)
	if err != nil {
		return err
	}
	for _, name := range h.Executables {
		// git's own template leaves executable samples behind, under names git
		// never starts.
		if strings.HasSuffix(name, ".sample") {
			continue
		}
		r.Findings = append(r.Findings, Finding{
			Family: catalog.FamilyHooks,
			Key:    "hooks/" + name,
			File:   filepath.Join(h.Dir, name),
			Reason: "an executable in the directory git takes its hooks from",
			Disarm: "-c core.hooksPath=/dev/null",
		})
	}
	return nil
}

// bind fills in the files each driver among the findings would run on.
func (r *Report) bind(l *repo.Layout, entries []gitconfig.Entry) error {
	attrs, err := gitattr.Load(l.GitDir, l.Worktree, entries)
	if err != nil {
		return err
	}
	bound := map[string][]string{}
	for _, d := range attrs.Report(entries) {
		if d.Armed() {
			bound[fmt.Sprintf("%s.%s", d.Family, d.Name)] = d.Files
		}
	}
	for i := range r.Findings {
		f := &r.Findings[i]
		if dot := strings.LastIndexByte(f.Key, '.'); dot >= 0 {
			f.Files = bound[f.Key[:dot]]
		}
	}
	return nil
}

func (r *Report) addEmbedded(found []repo.Bare, err error) {
	if err != nil {
		r.problem(err)
		return
	}
	for _, b := range found {
		em := Embedded{Path: b.Rel, Disarm: repo.DisarmEmbeddedBare}
		var entries []gitconfig.Entry
		var err error
		if b.Config != "" {
			entries, _, err = gitconfig.Load(b.Dir, b.Dir)
		}
		if err == nil {
			r.classify(entries)
			l := &repo.Layout{Root: b.Dir, GitDir: b.Dir, CommonDir: b.Dir, Worktree: b.Dir}
			err = r.addHooks(l, entries)
		}
		if err != nil {
			em.Unread = err.Error()
		}
		r.Embedded = append(r.Embedded, em)
	}
}

// gapFor answers the catalog gap an entry falls into: a key known to end in a
// program being run, for which there is no override.
func gapFor(e gitconfig.Entry) (catalog.Gap, bool) {
	for _, g := range catalog.NotCovered {
		first, last := strings.IndexByte(g.Name, '.'), strings.LastIndexByte(g.Name, '.')
		// A gap that begins with a dot is a file, not a key.
		if first <= 0 {
			continue
		}
		if strings.EqualFold(e.Section, g.Name[:first]) &&
			strings.EqualFold(e.Key, g.Name[last+1:]) &&
			(e.Subsection != "") == (first != last) {
			return g, true
		}
	}
	return catalog.Gap{}, false
}
