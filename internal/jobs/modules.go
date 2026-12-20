package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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
}

// sumFiles lists what go.sum names: the go.mod of every version that the
// resolution reads, and the source of those that can be built.
func sumFiles(sum []byte) (files []moduleFile, versions int, err error) {
	seen := map[string]bool{}
	add := func(rel string, optional bool) {
		if !seen[rel] {
			seen[rel] = true
			files = append(files, moduleFile{rel, optional})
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
		if !seen[at+".mod"] {
			versions++
		}
		add(at+".mod", false)
		add(at+".info", true)
		if !modOnly {
			add(at+".zip", false)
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
// and returns them as a Toolchain entry. Only the commit the session started
// at says which: a line that a session adds could otherwise bring in any
// module this computer has, a private one too. Nothing is downloaded. Go
// checks every file against go.sum in the job.
func (r *Runner) modules(ctx context.Context, session string) ([]string, error) {
	sum, _, err := r.Sessions.Base(ctx, session, "go.sum")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New(`the task has modules = "cache", and the commit this session started at has no go.sum`)
	}
	if err != nil {
		return nil, fmt.Errorf("go.sum: %w", err)
	}
	files, versions, err := sumFiles(sum)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "go", "env", "GOMODCACHE")
	cmd.Dir = "/"
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOFLAGS=", "GOWORK=off")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("the module cache was not found: %w", err)
	}
	cache := filepath.Join(strings.TrimSpace(string(out)), "cache", "download")

	// First what would be copied, so that the same files are copied once.
	h := sha256.New()
	var have []string
	var total int64
	missing := 0
	for _, f := range files {
		sum, size, err := hashFile(ctx, filepath.Join(cache, filepath.FromSlash(f.rel)))
		if errors.Is(err, fs.ErrNotExist) {
			if !f.optional {
				missing++
			}
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("the module cache: %w", err)
		}
		if total += size; total > maxModulesBytes {
			return nil, fmt.Errorf("the modules in go.sum come to more than %d MiB", maxModulesBytes>>20)
		}
		have = append(have, f.rel)
		fmt.Fprintf(h, "%s %s\n", sum, f.rel)
	}
	dir := filepath.Join(r.Store.dir, modulesPrefix+hex.EncodeToString(h.Sum(nil)))
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		if err := r.Store.stage(ctx, cache, have, dir); err != nil {
			return nil, fmt.Errorf("copying modules: %w", err)
		}
	} else if err != nil {
		return nil, err
	}
	now := time.Now()
	if err := os.Chtimes(dir, now, now); err != nil { // Prune goes by it
		return nil, err
	}
	digest, err := digestDir(ctx, dir)
	if err != nil {
		return nil, err
	}
	what := fmt.Sprintf("%d module version(s) of go.sum", versions)
	if missing > 0 {
		what += fmt.Sprintf(", %d file(s) of them not in this computer's module cache", missing)
	}
	return []string{dir, modulesDir, what, digest}, nil
}

// stage copies files from one directory to dir, which appears whole.
func (s *Store) stage(ctx context.Context, from string, files []string, dir string) error {
	tmp, err := os.MkdirTemp(s.dir, modulesPrefix+"tmp-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, rel := range files {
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
	if err := os.Rename(tmp, dir); err != nil {
		if _, there := os.Lstat(dir); there == nil {
			return nil // another process was faster
		}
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

// pruneModules removes copies that no job has used since.
func (s *Store) pruneModules(before time.Time) error {
	old, err := filepath.Glob(filepath.Join(s.dir, modulesPrefix+"*"))
	for _, d := range old {
		if fi, serr := os.Lstat(d); serr == nil && fi.ModTime().Before(before) {
			err = errors.Join(err, os.RemoveAll(d))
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
