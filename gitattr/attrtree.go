package gitattr

import (
	"bytes"
	"compress/zlib"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/polycratia/gitdisarm/gitconfig"
)

// EnvAttrSource names the environment variable that points git at a tree to
// read attributes from, which outweighs attr.tree as it does for git.
const EnvAttrSource = "GIT_ATTR_SOURCE"

const (
	// MaxTreeDepth bounds how deep a named tree is walked.
	MaxTreeDepth = 64
	// MaxObjectSize bounds how many bytes one object may inflate to, because
	// an object that arrived as a file says its own size.
	MaxObjectSize = 64 << 20
	// maxHops bounds symref resolution and the dereferencing of a commit or a
	// tag to the tree it names.
	maxHops = 8
)

// attrSource is the tree the attributes are to come from: GIT_ATTR_SOURCE in
// the environment that was scanned, or attr.tree with the last declaration
// winning, the environment outweighing the configuration as it does for git.
func attrSource(entries []gitconfig.Entry, env []string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], EnvAttrSource+"="); ok && v != "" {
			return v
		}
	}
	source := ""
	for _, e := range entries {
		if e.Section == "attr" && e.Subsection == "" && e.Key == "tree" && e.Value != "" {
			source = e.Value
		}
	}
	return source
}

// readAttrTree puts the .gitattributes of the named tree in place of the ones
// the work tree carries: the name is resolved against the git directory, and
// every object is read from its loose file with compress/zlib. An object that
// is packed, missing or malformed yields an error and nothing in their place,
// so that the caller can fail closed.
func (a *Attributes) readAttrTree() error {
	if a.GitDir == "" {
		return errors.New("no git directory to read the named tree from")
	}
	name, err := resolveSource(a.GitDir, a.AttrTree)
	if err != nil {
		return err
	}
	o := &objects{dir: filepath.Join(a.GitDir, "objects"), hashLen: len(name) / 2}
	tree, err := o.tree(name)
	if err != nil {
		return err
	}
	mark := len(a.Sources)
	byDir := map[string][]line{}
	if err := a.readTree(o, tree, "", 0, byDir); err != nil {
		a.Sources = a.Sources[:mark]
		return err
	}
	a.byDir = byDir
	return nil
}

// readTree reads the .gitattributes of one directory of a tree and of every
// directory below it. Macros are kept where git keeps them, which in a tree is
// its top-level file.
func (a *Attributes) readTree(o *objects, tree, dir string, depth int, byDir map[string][]line) error {
	if depth > MaxTreeDepth {
		return fmt.Errorf("%s: nested deeper than %d directories", a.AttrTree, MaxTreeDepth)
	}
	entries, err := o.entries(tree)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.name == "" || e.name == "." || e.name == ".." || strings.ContainsAny(e.name, "/\x00") {
			continue
		}
		path := e.name
		if dir != "" {
			path = dir + "/" + e.name
		}
		switch {
		case e.isTree():
			if err := a.readTree(o, e.object, path, depth+1, byDir); err != nil {
				return err
			}
		case e.name == ".gitattributes" && e.isFile():
			kind, body, err := o.read(e.object)
			if err != nil {
				return err
			}
			if kind != "blob" {
				return fmt.Errorf("%s: is a %s where a blob was named", path, kind)
			}
			var ls []line
			if err := a.readLines(&ls, bytes.NewReader(body), a.AttrTree+":"+path, dir, dir == ""); err != nil {
				return err
			}
			byDir[dir] = ls
		}
	}
	return nil
}

// objects reads the loose objects of one object directory.
type objects struct {
	dir     string
	hashLen int
}

// read inflates one loose object and returns its type and its body. A name no
// loose file holds is reported as such, because an object that is packed is
// one this cannot read.
func (o *objects) read(name string) (string, []byte, error) {
	if !isObjectName(name) {
		return "", nil, fmt.Errorf("%q: is no object name", name)
	}
	f, err := os.Open(filepath.Join(o.dir, name[:2], name[2:]))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil, fmt.Errorf("%s: no loose object file: the object is packed, missing or unreadable", name)
		}
		return "", nil, err
	}
	defer f.Close()
	zr, err := zlib.NewReader(f)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", name, err)
	}
	defer zr.Close()
	raw, err := io.ReadAll(io.LimitReader(zr, MaxObjectSize+1))
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", name, err)
	}
	if len(raw) > MaxObjectSize {
		return "", nil, fmt.Errorf("%s: object inflates to more than %d bytes", name, MaxObjectSize)
	}
	nul := bytes.IndexByte(raw, 0)
	if nul < 0 {
		return "", nil, fmt.Errorf("%s: object carries no header", name)
	}
	kind, size, ok := strings.Cut(string(raw[:nul]), " ")
	if !ok || kind == "" {
		return "", nil, fmt.Errorf("%s: object header %q names no type and size", name, raw[:nul])
	}
	n, err := strconv.ParseInt(size, 10, 64)
	if err != nil {
		return "", nil, fmt.Errorf("%s: object header %q names no size", name, raw[:nul])
	}
	body := raw[nul+1:]
	if int64(len(body)) != n {
		return "", nil, fmt.Errorf("%s: object header says %d bytes, the object holds %d", name, n, len(body))
	}
	return kind, body, nil
}

// tree follows an object name to the tree it stands for: a tree is one itself,
// a commit names one, and a tag leads to one.
func (o *objects) tree(name string) (string, error) {
	for hop := 0; hop < maxHops; hop++ {
		kind, body, err := o.read(name)
		if err != nil {
			return "", err
		}
		field := ""
		switch kind {
		case "tree":
			return name, nil
		case "commit":
			field = "tree"
		case "tag":
			field = "object"
		default:
			return "", fmt.Errorf("%s: is a %s, which names no tree", name, kind)
		}
		next, ok := headerField(body, field)
		if !ok || !isObjectName(next) {
			return "", fmt.Errorf("%s: the %s names no %s", name, kind, field)
		}
		name = next
	}
	return "", fmt.Errorf("%s: names no tree within %d objects", name, maxHops)
}

// treeEntry is one entry of a tree: its mode as the tree spells it, its name,
// and the object it names.
type treeEntry struct {
	mode   string
	name   string
	object string
}

func (e treeEntry) isTree() bool { return e.mode == "40000" || e.mode == "040000" }

func (e treeEntry) isFile() bool { return e.mode == "100644" || e.mode == "100755" }

// entries reads one tree object: a mode, a space, a name, a NUL and the raw
// object name, repeated.
func (o *objects) entries(name string) ([]treeEntry, error) {
	kind, body, err := o.read(name)
	if err != nil {
		return nil, err
	}
	if kind != "tree" {
		return nil, fmt.Errorf("%s: is a %s where a tree was named", name, kind)
	}
	var out []treeEntry
	for len(body) > 0 {
		sp := bytes.IndexByte(body, ' ')
		if sp <= 0 {
			return nil, fmt.Errorf("%s: tree entry carries no mode", name)
		}
		e := treeEntry{mode: string(body[:sp])}
		rest := body[sp+1:]
		nul := bytes.IndexByte(rest, 0)
		if nul < 0 {
			return nil, fmt.Errorf("%s: tree entry carries no name", name)
		}
		e.name = string(rest[:nul])
		rest = rest[nul+1:]
		if len(rest) < o.hashLen {
			return nil, fmt.Errorf("%s: tree entry %q carries no object name", name, e.name)
		}
		e.object = hex.EncodeToString(rest[:o.hashLen])
		out = append(out, e)
		body = rest[o.hashLen:]
	}
	return out, nil
}

// headerField reads one field of the header an object carries, which ends at
// its first empty line.
func headerField(body []byte, key string) (string, bool) {
	for len(body) > 0 {
		var l []byte
		if nl := bytes.IndexByte(body, '\n'); nl >= 0 {
			l, body = body[:nl], body[nl+1:]
		} else {
			l, body = body, nil
		}
		if len(l) == 0 {
			return "", false
		}
		if v, ok := bytes.CutPrefix(l, []byte(key+" ")); ok {
			return string(v), true
		}
	}
	return "", false
}

// resolveSource turns the name a tree source carries into the object name it
// stands for: a whole object name on its own, or a ref the git directory holds
// — loose or in packed-refs, with symbolic refs followed. A name that is no
// ref name at all is refused rather than turned into a path.
func resolveSource(gitDir, source string) (string, error) {
	name := strings.TrimSuffix(source, "^{tree}")
	if isObjectName(name) {
		return strings.ToLower(name), nil
	}
	for hop := 0; hop < maxHops; hop++ {
		value, err := readRef(gitDir, name)
		if err != nil {
			return "", fmt.Errorf("%s: %w", source, err)
		}
		if target, ok := strings.CutPrefix(value, "ref:"); ok {
			name = strings.TrimSpace(target)
			continue
		}
		if !isObjectName(value) {
			return "", fmt.Errorf("%s: %q is no object name", source, value)
		}
		return strings.ToLower(value), nil
	}
	return "", fmt.Errorf("%s: symbolic refs lead nowhere within %d hops", source, maxHops)
}

// readRef reads what one ref name holds, trying the places git tries and then
// packed-refs.
func readRef(gitDir, name string) (string, error) {
	if !validRefName(name) {
		return "", fmt.Errorf("%q is no ref name", name)
	}
	candidates := []string{name}
	if !strings.HasPrefix(name, "refs/") {
		candidates = append(candidates,
			"refs/"+name,
			"refs/tags/"+name,
			"refs/heads/"+name,
			"refs/remotes/"+name,
			"refs/remotes/"+name+"/HEAD",
		)
	}
	for _, c := range candidates {
		b, err := os.ReadFile(filepath.Join(gitDir, filepath.FromSlash(c)))
		if err != nil {
			continue
		}
		if v := firstLine(string(b)); v != "" {
			return v, nil
		}
	}
	packed, err := os.ReadFile(filepath.Join(gitDir, "packed-refs"))
	if err == nil {
		for _, l := range strings.Split(string(packed), "\n") {
			if l == "" || l[0] == '#' || l[0] == '^' {
				continue
			}
			object, ref, ok := strings.Cut(l, " ")
			if !ok {
				continue
			}
			for _, c := range candidates {
				if strings.TrimSpace(ref) == c {
					return object, nil
				}
			}
		}
	}
	return "", errors.New("names no ref this repository holds")
}

// validRefName is the part of git's refname check this question needs, and the
// guard that keeps a ref name from leading out of the git directory.
func validRefName(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || filepath.IsAbs(name) {
		return false
	}
	for i := 0; i < len(name); i++ {
		if c := name[i]; c <= ' ' || c == 0x7f || strings.IndexByte("~^:?*[\\", c) >= 0 {
			return false
		}
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return !strings.Contains(name, "..") && !strings.HasSuffix(name, ".lock")
}

// isObjectName reports whether the text is a whole object name of either hash
// length.
func isObjectName(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		lower := s[i] | 0x20
		if !(s[i] >= '0' && s[i] <= '9') && !(lower >= 'a' && lower <= 'f') {
			return false
		}
	}
	return true
}

func firstLine(s string) string {
	if nl := strings.IndexByte(s, '\n'); nl >= 0 {
		s = s[:nl]
	}
	return strings.TrimSpace(strings.TrimSuffix(s, "\r"))
}
