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
	"strings"
	"time"
)

// tool is a program a task can name, with what it needs in the job.
type tool struct {
	program string   // path in the job
	dirs    []string // as Action.Toolchain
	env     []string
	check   []string // arguments with which it does nothing and exits with 0
}

// tools are the programs a task can name. Each is resolved on this machine,
// never through the repository.
var tools = map[string]func(context.Context) (*tool, error){"go": goTool}

// toolGuards are the files that decide which of the owner's check files a
// program runs, and what those call, as patterns: a go.mod in a directory
// takes it out of "./...", and so can a go.work; the functions that a test
// compares with can be in vendor. They are not replaced, because the job
// would then not see a change that a merge brings in. The vendor directory
// of a nested module is guarded too: see ProjectOptions.ModuleVendor.
var toolGuards = map[string][]string{"go": {"go.mod", "go.work", "/vendor"}}

const goRoot = "/go"

// goTool is the Go installation that the owner's PATH finds. Modules that the
// repository does not vendor are not available to a job.
func goTool(ctx context.Context) (*tool, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "env", "GOROOT")
	cmd.Dir = "/" // no go.mod of a repository decides which toolchain this is
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOFLAGS=", "GOWORK=off")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("no Go installation was found: %w", err)
	}
	root, err := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	if err != nil {
		return nil, fmt.Errorf("the Go installation: %w", err)
	}
	b, err := os.ReadFile(filepath.Join(root, "VERSION"))
	if err != nil {
		return nil, fmt.Errorf("the Go installation: %w", err)
	}
	version, _, _ := strings.Cut(string(b), "\n")
	sum, err := digestDir(ctx, root)
	if err != nil {
		return nil, fmt.Errorf("the Go installation in %s: %w", root, err)
	}
	return &tool{
		program: goRoot + "/bin/go",
		check:   []string{"version"},
		dirs:    []string{root, goRoot, version, sum},
		env: []string{
			"CGO_ENABLED=0", "GOCACHE=/tmp/go-cache", "GOENV=off", "GOPATH=/tmp/gopath", "GOPROXY=off",
			"GOROOT=" + goRoot, "GOSUMDB=off", "GOTELEMETRY=off", "GOTOOLCHAIN=local",
		},
	}, nil
}

// digestDir covers the path, mode and content of everything in dir. A link
// that leads out of it is refused: the job would not find what it leads to.
func digestDir(ctx context.Context, dir string) (string, error) {
	h := sha256.New()
	field := func(s string) {
		e := encoder{}
		e.text(s)
		h.Write(e.b)
	}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err = errors.Join(err, ctx.Err()); err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		field(rel)
		field(fi.Mode().String())
		switch fi.Mode().Type() {
		case fs.ModeDir:
		case fs.ModeSymlink:
			to, err := filepath.EvalSymlinks(p)
			if err != nil {
				return err
			}
			if in, err := filepath.Rel(dir, to); err != nil || !filepath.IsLocal(in) {
				return fmt.Errorf("%s leads out of the directory, so a job could not use it", rel)
			}
			to, err = os.Readlink(p)
			field(to)
			return err
		case 0:
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer f.Close()
			one := sha256.New()
			if _, err := io.Copy(one, f); err != nil {
				return err
			}
			field(string(one.Sum(nil)))
		default:
			return fmt.Errorf("%s is not a file, a directory or a link", rel)
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil)), err
}
