package jobs

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// cached puts a module of one Go file into a module cache, and returns its
// lines of go.sum.
func cached(t *testing.T, cache, path, version, source string) string {
	t.Helper()
	mod := "module " + path + "\n\ngo 1.25\n"
	files := [][2]string{{"a.go", source}, {"go.mod", mod}}
	h1 := func(prefix string, files [][2]string) string {
		h := sha256.New()
		for _, f := range files {
			fmt.Fprintf(h, "%x  %s\n", sha256.Sum256([]byte(f[1])), prefix+f[0])
		}
		return "h1:" + base64.StdEncoding.EncodeToString(h.Sum(nil))
	}
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	prefix := path + "@" + version + "/"
	for _, f := range files {
		one, err := w.Create(prefix + f[0])
		if err != nil {
			t.Fatal(err)
		}
		one.Write([]byte(f[1]))
	}
	w.Close()
	at := filepath.Join(cache, "cache", "download", filepath.FromSlash(escapeModule(path)), "@v")
	if err := os.MkdirAll(at, 0o755); err != nil {
		t.Fatal(err)
	}
	for ext, data := range map[string][]byte{".mod": []byte(mod), ".zip": b.Bytes(), ".info": []byte(`{"Version":"` + version + `"}`)} {
		if err := os.WriteFile(filepath.Join(at, version+ext), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return path + " " + version + " " + h1(prefix, files) + "\n" + path + " " + version + "/go.mod " + h1("", files[1:]) + "\n"
}

func modulesProject(t *testing.T, cache string) *project {
	dep := cached(t, cache, "example.test/Dep", "v1.2.0", "package dep\n\nconst N = 3\n")
	return newProject(t, map[string]string{
		TasksFile:  strings.Replace(tasksToml, "pinned  =", "modules = \"cache\"\npinned  =", 1),
		"go.mod":   "module example.test/m\n\ngo 1.25\n\nrequire example.test/Dep v1.2.0\n",
		"go.sum":   dep + "example.test/gone v0.1.0/go.mod h1:AAAA\n",
		"limit.go": "package m\n\nimport dep \"example.test/Dep\"\n\nfunc Limit() int { return dep.N }\n",
	})
}

func names(t *testing.T, dir string) (list []string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			list = append(list, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// Only what the owner's go.sum names is there. A line that the session adds
// brings in nothing.
func TestModulesAreTheOwners(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("GOMODCACHE", cache)
	p := modulesProject(t, cache)
	private := cached(t, cache, "example.test/private", "v1.0.0", "package private\n\nconst Secret = `CANARY`\n")
	sum, err := os.ReadFile(filepath.Join(p.dir, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	p.edit(map[string]string{"go.sum": string(sum) + private})
	entry, err := p.modules(t.Context(), p.info.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"example.test/!dep/@v/v1.2.0.info", "example.test/!dep/@v/v1.2.0.mod", "example.test/!dep/@v/v1.2.0.zip"}
	if got := names(t, entry[0]); !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if entry[1] != modulesDir || entry[2] != "2 module version(s) of go.sum, 1 file(s) of them not in this computer's module cache" {
		t.Errorf("%q", entry)
	}
	// The same again is the same record. Another content is another one.
	if again, err := p.modules(t.Context(), p.info.SessionID); err != nil || !slices.Equal(again, entry) {
		t.Errorf("%q, %v", again, err)
	}
	if err := os.WriteFile(filepath.Join(cache, "cache/download/example.test/!dep/@v/v1.2.0.zip"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	other, err := p.modules(t.Context(), p.info.SessionID)
	if err != nil || other[0] == entry[0] || other[3] == entry[3] {
		t.Errorf("%q, %v", other, err)
	}
	// A damaged copy is made again, under the same record.
	if err := os.Truncate(filepath.Join(other[0], "example.test/!dep/@v/v1.2.0.mod"), 0); err != nil {
		t.Fatal(err)
	}
	if again, err := p.modules(t.Context(), p.info.SessionID); err != nil || !slices.Equal(again, other) {
		t.Errorf("after damage: %q, %v", again, err)
	}
	// What the owner commits later counts once the session has it.
	later := cached(t, cache, "example.test/later", "v1.0.0", "package later\n")
	if err := os.WriteFile(filepath.Join(p.dir, "go.sum"), []byte(string(sum)+later), 0o644); err != nil {
		t.Fatal(err)
	}
	p.git("commit", "-q", "-am", "a dependency")
	if again, err := p.modules(t.Context(), p.info.SessionID); err != nil || !slices.Equal(again, other) {
		t.Errorf("before the update: %q, %v", again, err)
	}
	p.edit(map[string]string{"go.sum": string(sum)})
	if _, err := p.Sessions.Update(t.Context()); err != nil {
		t.Fatal(err)
	}
	if updated, err := p.modules(t.Context(), p.info.SessionID); err != nil || !slices.Contains(names(t, updated[0]), "example.test/later/@v/v1.0.0.zip") {
		t.Errorf("after the update: %q, %v", updated, err)
	}
	if left, _ := filepath.Glob(filepath.Join(p.state, "jobs", modulesPrefix+"tmp-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
	// Copies go once nothing has used them for long.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(entry[0], old, old); err != nil {
		t.Fatal(err)
	}
	if err := p.Store.Prune(time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	_, gone := os.Lstat(entry[0])
	if _, err := os.Lstat(other[0]); err != nil || !errors.Is(gone, fs.ErrNotExist) {
		t.Errorf("after pruning: %v, %v", gone, err)
	}
}

func TestSumFilesRefuses(t *testing.T) {
	for _, l := range []string{
		"a.test/b v1.0.0\n", "../b v1.0.0 h1:x\n", "a/../../b v1.0.0 h1:x\n", "/a v1.0.0 h1:x\n", "a//b v1.0.0 h1:x\n",
		"a.test/b ../v1 h1:x\n", "a.test/b v1/../../x h1:x\n", "a.test/b latest h1:x\n", "a\\b v1.0.0 h1:x\n",
	} {
		if files, _, err := sumFiles([]byte("ok.test/a v1.0.0 h1:x\n" + l)); err == nil || !strings.Contains(err.Error(), "line 2") {
			t.Errorf("%q: %v, %v", l, files, err)
		}
	}
}

// The real go resolves and builds from them, without a network, and refuses
// one that is not what go.sum says.
func TestModulesInAJob(t *testing.T) {
	need(t)
	if testing.Short() {
		t.Skip("compiles Go in jobs")
	}
	cache := t.TempDir()
	t.Setenv("GOMODCACHE", cache)
	p := modulesProject(t, cache)
	ask := p.ask("test")
	ask.Pinned = true
	j, _ := p.run(ask, Completed)
	if r := j.Receipt(); !strings.Contains(r, "also there, read-only: 2 module version(s) of go.sum, 1 file(s)") {
		t.Errorf("%s", r)
	}
	// The cache changes between the approval and the start: nothing runs.
	ask = p.ask("test")
	late := p.approved(ask)
	cached(t, cache, "example.test/Dep", "v1.2.0", "package dep\n\nconst N = 4\n")
	if _, err := p.Launch(t.Context(), late.Session, late.ID); err == nil {
		t.Error("started with other modules than those approved")
	}
	if _, err := p.Store.Cancel(late.Session, late.ID); err != nil {
		t.Fatal(err)
	}
	if _, out := p.run(p.ask("test"), Failed); !strings.Contains(out, "checksum mismatch") {
		t.Errorf("%s", out)
	}
}

// A copy never appears under the name of other content, and what a killed
// repochat left goes after a day.
func TestModuleCopiesAreWhole(t *testing.T) {
	from, s := t.TempDir(), &Store{dir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(from, "a.mod"), []byte("module a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := []moduleFile{{rel: "a.mod"}}
	want, have, _, err := inventory(t.Context(), from, files)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(from, "a.mod"), []byte("module b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.dir, modulesPrefix+want)
	if err := s.stage(t.Context(), from, files, have, want, dir); err == nil {
		t.Error("a file that changed after it was listed was copied")
	}
	if left, _ := os.ReadDir(s.dir); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}

	old, fresh := filepath.Join(s.dir, modulesPrefix+"tmp-1"), filepath.Join(s.dir, modulesPrefix+"tmp-2")
	for _, d := range []string{old, fresh} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ago := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(old, ago, ago); err != nil {
		t.Fatal(err)
	}
	if err := s.pruneModules(time.Now().Add(-30 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(old); !os.IsNotExist(err) {
		t.Errorf("the old leftover is still there: %v", err)
	}
	if _, err := os.Lstat(fresh); err != nil {
		t.Errorf("a copy that may be in the making is gone: %v", err)
	}
}
