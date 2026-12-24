package localfs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// ErrMoved reports that a path leads to another location than when it was
// located: a link on it was changed meanwhile (Place.Check). It is wrapped
// by a *PathError.
var ErrMoved = errors.New("a link on the path was changed while the job was being prepared")

// Place is a local path together with the location it led to when it was
// located (Locate). A job plans with a path before it claims it (Claims),
// and until then another job, a restore or a move, can change the links on
// it. So a job that decided anything from where a path led (what to keep a
// tool out of, the location to hand it) checks the place again once the
// path is claimed.
type Place struct {
	// Path is the path, cleaned.
	Path string
	// Target is where it led: Path with every link and junction resolved,
	// through its deepest existing ancestor, as Resolve resolves it.
	Target string
}

// Locate returns the place of the absolute path. It checks nothing against
// a policy. Errors are *PathError values, as from Resolve.
func Locate(path string) (Place, error) {
	clean, err := cleanAbs(path)
	if err != nil {
		return Place{}, err
	}
	target, err := resolve(clean)
	if err != nil {
		return Place{}, err
	}
	return Place{Path: clean, Target: target}, nil
}

// Check fails with ErrMoved when the path leads elsewhere now, and with
// the errors of Locate.
func (p Place) Check() error {
	now, err := resolve(p.Path)
	if err != nil {
		return err
	}
	if !sameLocation(now, p.Target) {
		return &PathError{Path: p.Path, Err: fmt.Errorf("%w: it led to %s and now leads to %s", ErrMoved, p.Target, now)}
	}
	return nil
}

// IsLink reports whether the path itself, its last component, is a
// symbolic link or, on Windows, a junction or a mount point. Links before
// the last component do not count, nor does a path that does not exist.
func IsLink(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return info.Mode()&fs.ModeSymlink != 0 || info.Mode()&fs.ModeIrregular != 0 && isLink(path)
}

// Holds returns the first of the absolute paths inner that the folder
// outer holds (Inside), as written or resolved, or "" when it holds none.
// Errors are those of Inside.
func Holds(outer string, inner []string) (string, error) {
	for _, i := range inner {
		rels, err := Inside(outer, i)
		if err != nil {
			return "", err
		}
		if len(rels) > 0 {
			return i, nil
		}
	}
	return "", nil
}
