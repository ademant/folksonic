package scanner

import (
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ignoreMarker is a file that keeps its folder, and everything below it, out of
// the library (#269).
const ignoreMarker = ".tinysonicignore"

// Rules say what is left out of the library besides folders with a marker file.
// The scan, the watcher and the walk of new folders share them.
type Rules struct {
	// Exclude are glob patterns (path.Match). One without a slash matches the
	// name of any file or folder, one with a slash the path from the music
	// folder. Everything below a matching folder is left out.
	Exclude []string
	// Hidden includes names that start with a dot. The ._ files of macOS are
	// left out in any case.
	Hidden bool
}

// SetRules sets what scans and the watcher leave out. Call it before they start.
func (p *Progress) SetRules(r Rules) { p.rules = r }

// hiddenName reports whether a name is hidden. "...And Justice for All" and
// ".38 Special" are titles and not hidden.
func hiddenName(name string) bool {
	return len(name) > 1 && name[0] == '.' && name[1] != '.' && (name[1] < '0' || name[1] > '9')
}

// excludedName applies the rules to the file or folder at rel, a path from its
// music folder. It does not look at the folders above.
func (r Rules) excludedName(rel string) bool {
	name := filepath.Base(rel)
	if strings.HasPrefix(name, "._") || !r.Hidden && hiddenName(name) {
		return true
	}
	rel = filepath.ToSlash(rel)
	for _, p := range r.Exclude {
		subject := name
		if strings.Contains(p, "/") {
			subject = rel
		}
		if ok, _ := path.Match(p, subject); ok {
			return true
		}
	}
	return false
}

// excluded reports whether the file or folder at p is left out: by its own
// name, by a folder above it, or by a marker. Only what lies below the
// innermost music folder counts, since that folder was configured on purpose.
func (r Rules) excluded(roots []string, p string) bool {
	root := innermostRoot(roots, p)
	if root == "" {
		return false
	}
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	if marked(root) {
		return true
	}
	if rel == "." {
		return false
	}
	at := ""
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		at = filepath.Join(at, part)
		if r.excludedName(at) || marked(filepath.Join(root, at)) {
			return true
		}
	}
	return false
}

// excludedFile is excluded for a file in a folder that is known to be included.
// It does not look at the disk.
func (r Rules) excludedFile(roots []string, p string) bool {
	rel, err := filepath.Rel(innermostRoot(roots, p), p)
	return err == nil && r.excludedName(rel)
}

// marked reports whether dir has a marker file. For a file it is false.
func marked(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ignoreMarker))
	return err == nil
}
