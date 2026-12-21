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

// modulesNow is modules for a job that has already ended.
func (p *project) modulesNow() (entry, names []string, err error) {
	entry, names, release, err := p.modules(p.t.Context(), p.info.SessionID)
	if err == nil {
		release()
	}
	return entry, names, err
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
	entry, all, err := p.modulesNow()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"example.test/!dep/@v/v1.2.0.info", "example.test/!dep/@v/v1.2.0.mod", "example.test/!dep/@v/v1.2.0.zip"}
	if got := names(t, entry[0]); !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if !slices.Equal(all, []string{"example.test/Dep v1.2.0"}) {
		t.Errorf("the owner is told %q", all)
	}
	if entry[1] != modulesDir || entry[2] != "2 module version(s) of go.sum, 1 file(s) of them not in this computer's module cache" {
		t.Errorf("%q", entry)
	}
	// The same again is the same record. Another content is another one.
	if again, _, err := p.modulesNow(); err != nil || !slices.Equal(again, entry) {
		t.Errorf("%q, %v", again, err)
	}
	if err := os.WriteFile(filepath.Join(cache, "cache/download/example.test/!dep/@v/v1.2.0.zip"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	other, _, err := p.modulesNow()
	if err != nil || other[0] == entry[0] || other[3] == entry[3] {
		t.Errorf("%q, %v", other, err)
	}
	// A damaged copy is made again, under the same record.
	if err := os.Truncate(filepath.Join(other[0], "example.test/!dep/@v/v1.2.0.mod"), 0); err != nil {
		t.Fatal(err)
	}
	if again, _, err := p.modulesNow(); err != nil || !slices.Equal(again, other) {
		t.Errorf("after damage: %q, %v", again, err)
	}
	// What the owner commits later counts once the session has it.
	later := cached(t, cache, "example.test/later", "v1.0.0", "package later\n")
	if err := os.WriteFile(filepath.Join(p.dir, "go.sum"), []byte(string(sum)+later), 0o644); err != nil {
		t.Fatal(err)
	}
	p.git("commit", "-q", "-am", "a dependency")
	if again, _, err := p.modulesNow(); err != nil || !slices.Equal(again, other) {
		t.Errorf("before the update: %q, %v", again, err)
	}
	p.edit(map[string]string{"go.sum": string(sum)})
	if _, err := p.Sessions.Update(t.Context()); err != nil {
		t.Fatal(err)
	}
	if updated, _, err := p.modulesNow(); err != nil || !slices.Contains(names(t, updated[0]), "example.test/later/@v/v1.0.0.zip") {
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

// A copy that a job uses is not removed, even damaged, before the job ends.
func TestModulesInUseStay(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("GOMODCACHE", cache)
	p := modulesProject(t, cache)
	entry, _, release, err := p.modules(t.Context(), p.info.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Store.Prune(time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(entry[0]); err != nil {
		t.Fatalf("pruned while in use: %v", err)
	}
	mod := filepath.Join(entry[0], "example.test/!dep/@v/v1.2.0.mod")
	if err := os.Truncate(mod, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.modulesNow(); err == nil || !strings.Contains(err.Error(), "is using the copies") {
		t.Errorf("a copy in use was remade: %v", err)
	}
	if _, err := os.Lstat(mod); err != nil {
		t.Errorf("a file of the copy in use is gone: %v", err)
	}
	release()
	again, _, release, err := p.modules(t.Context(), p.info.SessionID)
	if err != nil || !slices.Equal(again, entry) {
		t.Fatalf("%q, %v", again, err)
	}
	release()
	if err := p.Store.Prune(time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(entry[0]); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("not pruned once unused: %v", err)
	}
}

func TestNewModules(t *testing.T) {
	at := time.Now()
	job := func(id string, age time.Duration, s State, modules ...string) *Job {
		return &Job{ID: id, State: s, Created: at.Add(-age), Modules: modules, Action: &Action{RepoID: "r"}}
	}
	now := job("now", 0, Waiting, "a v1", "b v2")
	elsewhere := job("elsewhere", 1, Completed, "a v1", "b v2")
	elsewhere.Action = &Action{RepoID: "other"}
	list := []*Job{now, elsewhere, job("denied", 1, Denied, "a v1", "b v2"), job("expired", 1, Expired, "a v1", "b v2"), job("none", 1, Completed)}
	if added, before := NewModules(list, now); before != nil || len(added) != 2 {
		t.Errorf("%q, %+v", added, before)
	}
	// The latest by age, wherever it is in the list.
	list = append(list, job("last", 2, Failed, "a v1", "b v1"), job("older", 3, Completed, "a v1", "b v2"))
	if added, before := NewModules(list, now); before == nil || before.ID != "last" || !slices.Equal(added, []string{"b v2"}) {
		t.Errorf("%q, %+v", added, before)
	}
	if got := readable([]moduleFile{{rel: "a.mod", module: "a v1"}, {rel: "a.zip", module: "a v1"}, {rel: "b.mod", module: "b v1"}, {rel: "c.mod", module: "c v1"}}, []string{"a.mod", "a.zip", "b.mod"}); !slices.Equal(got, []string{"a v1", "b v1 (only its go.mod)"}) {
		t.Errorf("%q", got)
	}
}

// A task whose modules cannot be prepared is refused with the reason, not
// with a panic.
func TestModulesThatCannotBePrepared(t *testing.T) {
	need(t)
	cache := t.TempDir()
	t.Setenv("GOMODCACHE", cache)
	p := modulesProject(t, cache)
	p.git("rm", "-q", "go.sum")
	p.git("commit", "-q", "-m", "no go.sum")
	if _, err := p.Sessions.Update(t.Context()); err != nil {
		t.Fatal(err)
	}
	info, err := p.Sessions.Current(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p.info = info
	if _, err := p.Request(t.Context(), p.ask("test")); err == nil || !strings.Contains(err.Error(), "has no go.sum") {
		t.Errorf("%v", err)
	}
}
