package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	modulesPrefix   = ".modules-"
	modulesDir      = "/modules" // in the job
	maxModulesBytes = 1 << 30
)

var (
	modulePathRe    = regexp.MustCompile(`^[A-Za-z0-9_~-][A-Za-z0-9._~-]*(?:/[A-Za-z0-9_~-][A-Za-z0-9._~-]*)*$`)
	moduleVersionRe = regexp.MustCompile(`^v[0-9][A-Za-z0-9.+-]*$`)
)

// moduleFile is a file that go.sum calls for, relative to a module proxy's
// root, which is also the layout of cache/download in a module cache.
type moduleFile struct {
	rel      string
	optional bool
	module   string // path and version
}

// sumFiles lists what go.sum names: the go.mod of every version that the
// resolution reads, and the source of those that can be built.
func sumFiles(sum []byte) (files []moduleFile, versions int, err error) {
	seen := map[string]bool{}
	add := func(rel, module string, optional bool) {
		if !seen[rel] {
			seen[rel] = true
			files = append(files, moduleFile{rel, optional, module})
		}
	}
	n := 0
	for l := range strings.Lines(string(sum)) {
		n++
		f := strings.Fields(l)
		if len(f) == 0 {
			continue
		}
		if len(f) != 3 {
			return nil, 0, fmt.Errorf("go.sum, line %d: want a module, a version and a hash", n)
		}
		version, modOnly := strings.CutSuffix(f[1], "/go.mod")
		if !modulePathRe.MatchString(f[0]) || !moduleVersionRe.MatchString(version) {
			return nil, 0, fmt.Errorf("go.sum, line %d: not a module and a version", n)
		}
		at := escapeModule(f[0]) + "/@v/" + escapeModule(version)
		if !filepath.IsLocal(at) {
			return nil, 0, fmt.Errorf("go.sum, line %d: not a module path", n)
		}
		name := f[0] + " " + version
		if !seen[at+".mod"] {
			versions++
		}
		add(at+".mod", name, false)
		add(at+".info", name, true)
		if !modOnly {
			add(at+".zip", name, false)
		}
	}
	return files, versions, nil
}

// escapeModule writes a capital letter as "!" and the small one, as module
// caches and proxies do.
func escapeModule(s string) string {
	var b strings.Builder
	for _, c := range s {
		if 'A' <= c && c <= 'Z' {
			b.WriteByte('!')
			c += 'a' - 'A'
		}
		b.WriteRune(c)
	}
	return b.String()
}

// modules makes the modules that the owner's go.sum names available to a job,
// and returns them as a Toolchain entry. Only the last commit of the owner's
// that the session contains says which: a line that a session adds could
// otherwise bring in any module this computer has, a private one too. Nothing
// is downloaded. Go checks every file against go.sum in the job. names are the
// modules that the job can read, for the owner alone: no result for ChatGPT has
// them.
//
// While release has not been called, no copy is removed: hold it until the job
// that reads the copy has ended.
func (r *Runner) modules(ctx context.Context, session string) (entry, names []string, release func(), err error) {
	sum, _, err := r.Sessions.Latest(ctx, session, "go.sum")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil, errors.New(`the task has modules = "cache", and your branch, as this session has it, has no go.sum`)
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("go.sum: %w", err)
	}
	files, versions, err := sumFiles(sum)
	if err != nil {
		return nil, nil, nil, err
	}
	cmd := exec.CommandContext(ctx, "go", "env", "GOMODCACHE")
	cmd.Dir = "/"
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOFLAGS=", "GOWORK=off")
	out, err := cmd.Output()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("the module cache was not found: %w", err)
	}
	cache := filepath.Join(strings.TrimSpace(string(out)), "cache", "download")

	want, have, missing, err := inventory(ctx, cache, files)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("the module cache: %w", err)
	}
	dir := filepath.Join(r.Store.dir, modulesPrefix+want)
	lock, err := r.Store.useModules(ctx, dir, files, want)
	if err != nil {
		return nil, nil, nil, err
	}
	defer func() {
		if err != nil {
			lock.Close()
		}
	}()
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		if err := r.Store.stage(ctx, cache, files, have, want, dir); err != nil {
			return nil, nil, nil, fmt.Errorf("copying modules: %w", err)
		}
	} else if err != nil {
		return nil, nil, nil, err
	}
	now := time.Now()
	if err := os.Chtimes(dir, now, now); err != nil { // Prune goes by it
		return nil, nil, nil, err
	}
	digest, err := digestDir(ctx, dir)
	if err != nil {
		return nil, nil, nil, err
	}
	what := fmt.Sprintf("%d module version(s) of go.sum", versions)
	if missing > 0 {
		what += fmt.Sprintf(", %d file(s) of them not in this computer's module cache", missing)
	}
	return []string{dir, modulesDir, what, digest}, readable(files, have), func() { lock.Close() }, nil
}

// readable names the modules among the files that are there, and says which of
// them have no source, only a go.mod.
func readable(files []moduleFile, have []string) (names []string) {
	there := map[string]bool{}
	for _, rel := range have {
		there[rel] = true
	}
	source := map[string]bool{}
	for _, f := range files {
		if there[f.rel] && !f.optional {
			source[f.module] = source[f.module] || strings.HasSuffix(f.rel, ".zip")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(source)) {
		if !source[name] {
			name += " (only its go.mod)"
		}
		names = append(names, name)
	}
	return names
}

// NewModules compares the modules that a job can read with those of the last
// run with modules, among the given jobs, whose approval was used. before is
// nil when there is none, and then all of them are new.
func NewModules(list []*Job, j *Job) (added []string, before *Job) {
	for _, o := range list {
		switch o.State {
		case Waiting, Denied, Expired:
			continue // never approved, or not known to have been
		}
		if o.ID != j.ID && len(o.Modules) > 0 && o.Action.RepoID == j.Action.RepoID && (before == nil || o.Created.After(before.Created)) {
			before = o
		}
	}
	for _, m := range j.Modules {
		if before == nil || !slices.Contains(before.Modules, m) {
			added = append(added, m)
		}
	}
	return added, before
}

// inventory identifies the content of those files that are in dir, and lists
// them. missing counts the others, without the optional ones.
func inventory(ctx context.Context, dir string, files []moduleFile) (id string, have []string, missing int, err error) {
	h := sha256.New()
	var total int64
	for _, f := range files {
		sum, size, err := hashFile(ctx, filepath.Join(dir, filepath.FromSlash(f.rel)))
		if errors.Is(err, fs.ErrNotExist) {
			if !f.optional {
				missing++
			}
			continue
		}
		if err != nil {
			return "", nil, 0, err
		}
		if total += size; total > maxModulesBytes {
			return "", nil, 0, fmt.Errorf("the modules in go.sum come to more than %d MiB", maxModulesBytes>>20)
		}
		have = append(have, f.rel)
		fmt.Fprintf(h, "%s %s\n", sum, f.rel)
	}
	return hex.EncodeToString(h.Sum(nil)), have, missing, nil
}

// modulesLock is held shared by each use of a copy, until its job has ended,
// and exclusively to remove one. Its name is not one of a copy.
const modulesLock = ".modules.lock"

func (s *Store) lockModules(how int) (*os.File, error) {
	return flock(filepath.Join(s.dir, modulesLock), how)
}

// useModules takes the lock for using the copy at dir, which has the content
// that want identifies or is not there. One that is there with other content
// is removed, which only nobody else's use allows.
func (s *Store) useModules(ctx context.Context, dir string, files []moduleFile, want string) (*os.File, error) {
	damaged := func() (bool, error) {
		if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		is, _, _, err := inventory(ctx, dir, files)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return err != nil || is != want, nil
	}
	lock, err := s.lockModules(syscall.LOCK_SH)
	if err != nil {
		return nil, err
	}
	bad, err := damaged()
	if err != nil || !bad {
		if err != nil {
			lock.Close()
		}
		return lock, err
	}
	// A power cut or a removal that was cut off left it so.
	lock.Close()
	ex, err := s.lockModules(syscall.LOCK_EX | syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, errors.New("a copy of the modules is damaged, and a job is using the copies now; ask again when it has ended")
	}
	if err != nil {
		return nil, err
	}
	if bad, err = damaged(); err == nil && bad { // again: it may have been made anew
		err = s.discard(dir)
	}
	ex.Close()
	if err != nil {
		return nil, err
	}
	return s.lockModules(syscall.LOCK_SH)
}

// stage copies files from one directory to dir, which appears whole and with
// the content that want identifies, or not at all.
func (s *Store) stage(ctx context.Context, from string, files []moduleFile, have []string, want, dir string) error {
	tmp, err := os.MkdirTemp(s.dir, modulesPrefix+"tmp-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, rel := range have {
		if err := ctx.Err(); err != nil {
			return err
		}
		to := filepath.Join(tmp, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		if err := copyFile(filepath.Join(from, filepath.FromSlash(rel)), to); err != nil {
			return err
		}
	}
	if is, _, _, err := inventory(ctx, tmp, files); err != nil {
		return err
	} else if is != want {
		return errors.New("the module cache changed meanwhile; try again")
	}
	if err := os.Rename(tmp, dir); err != nil {
		if _, there := os.Lstat(dir); there == nil {
			return nil // another process was faster
		}
		return err
	}
	return nil
}

// discard removes a copy. It loses its name first, so that a removal that is
// cut off leaves nothing to be used.
func (s *Store) discard(dir string) error {
	tmp, err := os.MkdirTemp(s.dir, modulesPrefix+"tmp-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := os.Rename(dir, filepath.Join(tmp, "old")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func hashFile(ctx context.Context, name string) (sum string, size int64, err error) {
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	fi, err := os.Stat(name)
	if err != nil {
		return "", 0, err
	}
	if !fi.Mode().IsRegular() {
		return "", 0, fmt.Errorf("%s is not a file", name)
	}
	f, err := os.Open(name)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	size, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), size, err
}

// pruneModules removes copies that no job has used since, and what a killed
// repochat left of one that it was making or removing.
func (s *Store) pruneModules(before time.Time) error {
	lock, err := s.lockModules(syscall.LOCK_EX | syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil // a job uses a copy: another time
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	old, err := filepath.Glob(filepath.Join(s.dir, modulesPrefix+"*"))
	for _, d := range old {
		fi, serr := os.Lstat(d)
		switch {
		case serr != nil:
		case strings.HasPrefix(filepath.Base(d), modulesPrefix+"tmp-"):
			if time.Since(fi.ModTime()) > 24*time.Hour {
				err = errors.Join(err, os.RemoveAll(d))
			}
		case fi.ModTime().Before(before):
			err = errors.Join(err, s.discard(d))
		}
	}
	return err
}

// withModules is the tool with the given modules in place of no source of
// modules at all.
func (t *tool) withModules(entry []string) {
	t.dirs = slices.Concat(t.dirs, entry)
	t.env = slices.Clone(t.env)
	for i, e := range t.env {
		if e == "GOPROXY=off" {
			t.env[i] = "GOPROXY=file://" + modulesDir
		}
	}
}
