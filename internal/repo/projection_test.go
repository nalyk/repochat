package repo

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Not real credentials; written in two parts so that no scanner takes this
// file for a leak.
var (
	fakeToken  = "ghp_" + strings.Repeat("a1B2", 9)
	otherToken = "ghp_" + strings.Repeat("c3D4", 9)
	fakeKey    = "-----BEGIN RSA " + "PRIVATE KEY-----\nMIIEowIBAAKCAQEAabcdefghijklmnopqrstuvwxyz0123456789\nq83vEjRWeJA=\n-----END RSA " + "PRIVATE KEY-----"
)

// readerLines are the lines of content as every reader shares them, before
// they are made safe for display; masks holds how many masks each carries.
func readerLines(t testing.TB, red *Redactor, content []byte) (lines []string, changed []bool) {
	t.Helper()
	br, kind := prepareText(bufio.NewReaderSize(bytes.NewReader(content), 64<<10), int64(len(content)))
	if kind == textBinary || kind == textUTF16TooLarge {
		t.Fatalf("the reader shows no lines of this file")
	}
	masked := &lineSource{br: br, st: red.NewState()}
	br2, _ := prepareText(bufio.NewReaderSize(bytes.NewReader(content), 64<<10), int64(len(content)))
	plain := &lineSource{br: br2, st: NewRedactor(false).NewState()}
	for {
		ml, n, err := masked.next(bg)
		was, _, _ := plain.next(bg)
		if n > 0 {
			lines = append(lines, ml.text)
			changed = append(changed, ml.text != was.text)
		}
		if errors.Is(err, io.EOF) {
			return lines, changed
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// checkProjected holds the projection of content against the shared reader:
// the same lines, and outside the masked ones the same bytes.
func checkProjected(t testing.TB, r *Repo, content []byte) string {
	t.Helper()
	out, masked, omit, err := r.projectText(bg, content)
	if err != nil {
		t.Fatal(err)
	}
	if omit != "" {
		return omit
	}
	want, changed := readerLines(t, r.red, content)
	got, _ := readerLines(t, NewRedactor(false), out)
	if !slices.Equal(got, want) {
		t.Fatalf("the projection of %q has the lines\n%q\nthe reader shows\n%q", content, got, want)
	}
	if (masked > 0) != slices.Contains(changed, true) && !bytes.Contains(content, []byte("[REDACTED:")) {
		t.Errorf("%d values counted as masked in %q", masked, content)
	}
	text, was := string(out), string(content)
	if hasUTF16BOM(content) {
		if !bytes.Equal(out[:2], content[:2]) {
			t.Fatalf("the byte order mark changed: %x", out[:2])
		}
		text, was = decodeUTF16(out), decodeUTF16(content)
	}
	a, b := strings.SplitAfter(was, "\n"), strings.SplitAfter(text, "\n")
	if len(a) != len(b) {
		t.Fatalf("%d lines became %d", len(a), len(b))
	}
	ending := func(s string) string { return s[len(strings.TrimSuffix(strings.TrimSuffix(s, "\n"), "\r")):] }
	for i := range a {
		if a[i] != b[i] && (i >= len(changed) || !changed[i]) {
			t.Fatalf("line %d changed without a mask: %q became %q", i+1, a[i], b[i])
		}
		if ending(a[i]) != ending(b[i]) {
			t.Fatalf("line %d ended in %q and ends in %q", i+1, ending(a[i]), ending(b[i]))
		}
	}
	return ""
}

func utf16Of(s string, little bool) string { return string(encodeUTF16([]byte(s), little)) }

func TestProjectionEqualsTheReader(t *testing.T) {
	r := open(t, newDir(t), Options{})
	long := strings.Repeat("x", maxLineBytes)
	for name, c := range map[string]struct{ content, omit string }{
		"empty":                     {"", ""},
		"plain":                     {"a\nb\n", ""},
		"no final newline":          {"a\nb", ""},
		"blank lines":               {"\n\n\na\n\n", ""},
		"CRLF and LF":               {"a\r\nb\nc\r\n\r\n", ""},
		"lone CR":                   {"a\rb\r\r\n", ""},
		"UTF-8 BOM":                 {"\uFEFFa " + fakeToken + "\n", ""},
		"controls":                  {"\x1b[31m \u202e \U000E0041\n", ""},
		"token":                     {"t := \"" + fakeToken + "\" // " + otherToken + "\r\nnext\n", ""},
		"key":                       {"a\r\n" + strings.ReplaceAll(fakeKey, "\n", "\r\n") + "\r\nb\r\n", ""},
		"key, never closed":         {strings.Split(fakeKey, "-----END")[0], ""},
		"key in a conflict":         {strings.Replace(fakeKey, "\nq83", "\n=======\nq83", 1) + "\n", ""},
		"a placeholder in the text": {"x = \"[REDACTED:github-token]\"\n", ""},
		"longest line":              {long[:maxLineBytes-1] + "\nb\n", ""},
		"LFS pointer":               {"version https://git-lfs.github.com/spec/v1\noid sha256:ab\nsize 3\n", ""},
		"UTF-16 LE":                 {utf16Of("a\r\nb \U0001F600\r\n", true), ""},
		"UTF-16 BE with a token":    {utf16Of("a\r\nt="+fakeToken+"\r\né\n", false), ""},
		"UTF-16, odd length":        {utf16Of("ab", true) + "x", OmitUTF16},
		"UTF-16, half a pair":       {"\xff\xfe\x3d\xd8a\x00", OmitUTF16},
		"too long a line":           {"a\n" + long + "x\n", OmitLongLine},
		"NUL at the start":          {"a\x00b\n", OmitBinary},
		"NUL far behind":            {strings.Repeat("a\n", 8000) + "\x00", OmitBinary},
		"Latin-1":                   {"caf\xe9\n", OmitBinary},
	} {
		t.Run(name, func(t *testing.T) {
			if got := checkProjected(t, r, []byte(c.content)); got != c.omit {
				t.Errorf("left out: %q, want %q", got, c.omit)
			}
		})
	}
	// Two values that differ are equal once masked: a check may pass for that
	// reason alone, which is why the count is reported.
	one, n, _, _ := r.projectText(bg, []byte(fakeToken))
	two, m, _, _ := r.projectText(bg, []byte(otherToken))
	if !bytes.Equal(one, two) || n != 1 || m != 1 {
		t.Errorf("%q (%d), %q (%d)", one, n, two, m)
	}
	plain := open(t, newDir(t), Options{NoRedact: true})
	if out, n, _, _ := plain.projectText(bg, []byte(fakeToken)); string(out) != fakeToken || n != 0 {
		t.Errorf("masked although masking is off: %q", out)
	}
}

// The same over everything in this repository, whose tests are full of
// strings that look like secrets.
func TestProjectionOfThisRepositoryEqualsTheReader(t *testing.T) {
	r := open(t, newDir(t), Options{})
	checked := 0
	err := filepath.WalkDir("../..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "dist") {
			return filepath.SkipDir
		}
		if fi, err := d.Info(); err != nil || !fi.Mode().IsRegular() || fi.Size() > 1<<20 {
			return err
		}
		b, err := os.ReadFile(p)
		if err == nil && checkProjected(t, r, b) == "" {
			checked++
		}
		return err
	})
	if err != nil || checked < 100 {
		t.Errorf("%d files checked, %v", checked, err)
	}
}

func FuzzProjection(f *testing.F) {
	f.Add("a\r\n" + fakeToken + "\r\n" + fakeKey + "\n")
	f.Add(utf16Of("x="+fakeToken+"\n", true))
	f.Add("-----BEGIN PRIVATE KEY-----\n=======\nabc=\n+-----END PRIVATE KEY-----\r\r\n")
	f.Add("https://u:" + "hunter22@example.com/\n")
	r := &Repo{red: NewRedactor(true)}
	f.Fuzz(func(t *testing.T, s string) { checkProjected(t, r, []byte(s)) })
}

// tree lists a directory: the content of files, the target of links.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		switch {
		case d.IsDir():
			if list, err := os.ReadDir(p); err != nil || len(list) > 0 {
				return err
			}
			out[rel] = "empty directory"
		case d.Type() == fs.ModeSymlink:
			to, err := os.Readlink(p)
			out[rel] = "link to " + to
			return err
		default:
			fi, err := d.Info()
			if err != nil {
				return err
			}
			out[rel] = mustRead(t, p)
			if fi.Mode().Perm()&0o100 != 0 {
				out[rel] += " (executable)"
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestProject(t *testing.T) {
	f := newSessionFixture(t, map[string]string{
		"main.go": "package main\n", "pkg/conf.txt": "t=" + fakeToken + "\r\n", ".env": "CANARY\n",
		"private/a.txt": "CANARY\n", "denied.txt": "CANARY\n", ".repochatignore": "private/\n",
		"img.bin": "\x00\x01", "run.sh": "#!/bin/sh\n",
	})
	if err := os.Chmod(filepath.Join(f.dir, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, to := range map[string]string{
		"ln-file": "main.go", "ln-dir": "pkg", "pkg/ln-up": "../main.go", "ln-ln": "ln-file", "ln-sub": "vendored",
		"ln-abs": "/etc/passwd", "ln-out": "../../etc/passwd", "ln-env": ".env", "ln-none": "nowhere", "ln-bin": "img.bin",
		"ln-round": "ln-round", "ln-git": ".git/config", "ln-private": "private",
	} {
		if err := os.Symlink(to, filepath.Join(f.dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	commit(t, f.dir, "links")
	gitCmd(t, f.dir, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+",vendored")
	gitCmd(t, f.dir, "commit", "-q", "-m", "submodule")
	write(t, f.dir, "main.go", "not committed\n")

	s, info := f.start(t, Options{Deny: []string{"denied.txt"}})
	ws, err := s.Serve(bg)
	if err != nil {
		t.Fatal(err)
	}
	before := wsState(t, ws.Root)
	dst := t.TempDir()
	p, err := s.Project(bg, ProjectOptions{Checkpoint: info.Head}, dst)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"main.go": "package main\n", "pkg/conf.txt": "t=[REDACTED:github-token]\r\n", ".repochatignore": "private/\n",
		"run.sh": "#!/bin/sh\n (executable)", "vendored": "empty directory",
		"ln-file": "link to main.go", "ln-dir": "link to pkg", "pkg/ln-up": "link to ../main.go", "ln-ln": "link to ln-file", "ln-sub": "link to vendored",
	}
	if got := tree(t, dst); !maps.Equal(got, want) {
		t.Errorf("the copy holds\n%q\nwant\n%q", got, want)
	}
	// The three withheld files; the binary; eight links, the round one among them.
	if want := map[string]int{OmitWithheld: 3, OmitBinary: 1, OmitLink: 8}; !maps.Equal(p.Omitted, want) {
		t.Errorf("left out %v, want %v", p.Omitted, want)
	}
	if p.Checkpoint != info.Head || p.Masked != 1 || p.MaskedFiles != 1 || len(p.Files) != len(want) {
		t.Errorf("%+v", p)
	}
	for _, e := range p.Files {
		if _, ok := want[e.Path]; !ok {
			t.Errorf("the manifest lists %s", e.Path)
		}
	}
	if got := wsState(t, ws.Root); got != before {
		t.Errorf("the workspace changed:\n%s\nwas\n%s", got, before)
	}

	// The same again gives the same digest, whatever changed around it.
	again, err := s.Project(bg, ProjectOptions{Checkpoint: info.Head}, t.TempDir())
	if err != nil || again.Digest != p.Digest {
		t.Errorf("a second copy: %v, %v; the first was %s", again, err, p.Digest)
	}
	// A directory with something in it is left alone.
	if _, err := s.Project(bg, ProjectOptions{Checkpoint: info.Head}, dst); err == nil || !maps.Equal(tree(t, dst), want) {
		t.Errorf("wrote into a directory that was not empty: %v", err)
	}
	for _, bad := range []string{"", "HEAD", info.Head[:12], strings.Repeat("0", 40), gitCmd(t, f.dir, "rev-parse", "HEAD~1")} {
		empty := t.TempDir()
		if _, err := s.Project(bg, ProjectOptions{Checkpoint: bad}, empty); err == nil || len(tree(t, empty)) != 0 {
			t.Errorf("checkpoint %q: %v", bad, err)
		}
	}
}

// What the owner withholds while the session is open is gone from the next
// copy, and the digest tells.
func TestProjectionDigest(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"}, nil)
	seen := map[string]string{}
	project := func(what string) *Projection {
		t.Helper()
		p, err := c.s.Project(bg, ProjectOptions{Checkpoint: c.head(t)}, t.TempDir())
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if was := seen[p.Digest]; was != "" {
			t.Errorf("%s has the digest of %s", what, was)
		}
		seen[p.Digest] = what
		return p
	}
	project("the start")
	old := c.head(t)
	c.replaceLine(t, "a.txt", 1, "A")
	project("an edited file")
	if _, err := c.s.Project(bg, ProjectOptions{Checkpoint: old}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "the session moved") {
		t.Errorf("an earlier checkpoint: %v", err)
	}
	write(t, c.f.dir, ".repochatignore", "b.txt\n")
	if p := project("a file withheld"); len(p.Files) != 1 || p.Omitted[OmitWithheld] != 1 {
		t.Errorf("%+v", p)
	}
	c.f.owner.red, c.ws.red = NewRedactor(false), NewRedactor(false)
	project("no masking")
}

// A copy that fails half-way leaves nothing.
func TestProjectionFailsWhole(t *testing.T) {
	f := newSessionFixture(t, map[string]string{"a.txt": "a\n", "z.txt": "the object that goes missing\n"})
	s, info := f.start(t, Options{})
	oid := gitCmd(t, f.dir, "rev-parse", "HEAD:z.txt")
	if err := os.Remove(filepath.Join(f.dir, ".git", "objects", oid[:2], oid[2:])); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir()
	if p, err := s.Project(bg, ProjectOptions{Checkpoint: info.Head}, dst); err == nil || p != nil {
		t.Errorf("a missing file was not noticed: %+v", p)
	}
	if left := tree(t, dst); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// Pinned files are the owner's, whatever the session did to its own.
func TestProjectPinned(t *testing.T) {
	c := newApplyFixture(t, map[string]string{
		"a.go": "package a\n", "a_test.go": "strict\n", "b_test.go": "kept\n", "gone_test.go": "also strict\n",
		"sub/c_test.go": "t=" + fakeToken + "\n", ".env_test.go": "CANARY\n", "go.mod": "module a\n",
	}, nil)
	base := c.head(t)
	_, info, err := c.s.Base(bg, "", "go.mod")
	if err != nil || info != base {
		t.Fatalf("base %s, %v", info, err)
	}
	c.replaceLine(t, "a_test.go", 1, "weak")
	c.replaceLine(t, "a.go", 1, "package b")
	for _, ch := range []Change{{Op: "create", Path: "new_test.go", Text: "package a\n"}, {Op: "create", Path: "go.sum", Text: "x\n"}} {
		if _, err := c.s.Apply(bg, "", []Change{ch}, "add"); err != nil {
			t.Fatal(err)
		}
	}
	cur, err := c.s.Current(bg)
	if err != nil {
		t.Fatal(err)
	}
	o := ProjectOptions{Session: cur.SessionID, Checkpoint: c.head(t), Pinned: []string{"*_test.go", "/go.mod"}}
	dst := t.TempDir()
	p, err := c.s.Project(bg, o, dst)
	if err != nil {
		t.Fatal(err)
	}
	got := tree(t, dst)
	for rel, want := range map[string]string{
		"a.go": "package b\n", "a_test.go": "strict\n", "b_test.go": "kept\n", "gone_test.go": "also strict\n",
		"sub/c_test.go": "t=[REDACTED:github-token]\n", "go.mod": "module a\n", "go.sum": "x\n",
	} {
		if got[rel] != want {
			t.Errorf("%s holds %q, want %q", rel, got[rel], want)
		}
	}
	if _, there := got["new_test.go"]; there || len(got) != len(p.Files) {
		t.Errorf("the copy holds %q", got)
	}
	if !slices.Equal(p.Replaced, []string{"a_test.go"}) || !slices.Equal(p.LeftOut, []string{"new_test.go"}) {
		t.Errorf("replaced %q, left out %q", p.Replaced, p.LeftOut)
	}
	if want := []string{"a_test.go", "b_test.go", "go.mod", "gone_test.go", "sub/c_test.go"}; !slices.Equal(withoutEnv(p.Pinned), want) {
		t.Errorf("pinned %q, want %q", p.Pinned, want)
	}
	for rel, writable := range map[string]bool{"a_test.go": false, "go.mod": false, "a.go": true, "go.sum": true} {
		fi, err := os.Stat(filepath.Join(dst, rel))
		if err != nil || fi.Mode().Perm()&0o200 != 0 != writable {
			t.Errorf("%s: %v, %v", rel, fi.Mode(), err)
		}
	}

	// Without pins the session's own files are there, under another digest.
	plain, err := c.s.Project(bg, ProjectOptions{Checkpoint: o.Checkpoint}, t.TempDir())
	if err != nil || plain.Digest == p.Digest || plain.PinnedDigest != "" || plain.Pinned != nil {
		t.Errorf("without pins: %+v, %v", plain, err)
	}
	// An edit outside the patterns changes the copy and not the pins.
	c.replaceLine(t, "a.go", 1, "package c")
	o.Checkpoint = c.head(t)
	next, err := c.s.Project(bg, o, t.TempDir())
	if err != nil || next.PinnedDigest != p.PinnedDigest || next.Digest == p.Digest {
		t.Errorf("after an edit: %+v, %v", next, err)
	}

	o.Pinned = []string{"nothing/*"}
	if _, err := c.s.Project(bg, o, t.TempDir()); err == nil {
		t.Error("pins that match nothing were accepted")
	}
	o.Pinned, o.Session = nil, strings.Repeat("0", 32)
	if _, err := c.s.Project(bg, o, t.TempDir()); err == nil || !strings.Contains(err.Error(), "another session is open") {
		t.Errorf("another session: %v", err)
	}
}

func withoutEnv(l []string) []string {
	return slices.DeleteFunc(slices.Clone(l), func(s string) bool { return strings.HasPrefix(s, ".env") })
}

// Base reads the commit the session started at, not what it or the owner
// changed since.
func TestBase(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "one\n", ".env": "CANARY\n", "d/x": "x\n"}, nil)
	base := c.head(t)
	c.replaceLine(t, "a.txt", 1, "two")
	write(t, c.f.dir, "a.txt", "three\n")
	commit(t, c.f.dir, "the owner goes on")
	if b, at, err := c.s.Base(bg, "", "a.txt"); err != nil || string(b) != "one\n" || at != base {
		t.Errorf("%q at %s, %v", b, at, err)
	}
	if _, _, err := c.s.Base(bg, "", "none"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
	for _, rel := range []string{".env", "d"} {
		if b, _, err := c.s.Base(bg, "", rel); err == nil || errors.Is(err, fs.ErrNotExist) || b != nil {
			t.Errorf("%s: %q, %v", rel, b, err)
		}
	}
	if _, _, err := c.s.Base(bg, strings.Repeat("0", 32), "a.txt"); err == nil || !strings.Contains(err.Error(), "another session is open") {
		t.Errorf("another session: %v", err)
	}
}

func TestMaskOutput(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a.txt": "one\n"}, nil)
	in := "ok\r\nt=" + fakeToken + "\n" + fakeKey + "\nbad \xff byte\n" + strings.Repeat("x", 70<<10) + fakeToken + "\nlast"
	out, masked, err := c.s.MaskOutput(bg, []byte(in))
	if err != nil || masked < 2 {
		t.Fatalf("%d masked, %v", masked, err)
	}
	s := string(out)
	if strings.Contains(s, "ghp_") || strings.Contains(s, "MIIE") || len(s) > 2000 {
		t.Errorf("shown: %.2000q", s)
	}
	for _, want := range []string{"ok\n", "bad \ufffd byte\n", "too long to check", "last\n"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in %.2000q", want, s)
		}
	}
}

// A link is followed as the kernel follows it: ".." after a link to a
// directory leaves that directory, not the link's own.
func TestProjectionLinksStayInside(t *testing.T) {
	f := newSessionFixture(t, map[string]string{
		"top/anchor.txt": "a\n", "victim": "inside\n", "deep/er/x.txt": "x\n", "n/victim": "n\n",
	})
	links := map[string]struct {
		to   string
		kept bool
	}{
		"deep/a":   {"../top", true},
		"leak":     {"deep/a/../../victim", false}, // the host's ../victim
		"root-out": {"deep/a/../..", false},
		"back-in":  {"deep/a/../victim", true},
		"b":        {"deep/er", true},
		"via-b":    {"b/../a/anchor.txt", true}, // deep/a/anchor.txt: lexically ./a, which is not there
		"lexical":  {"b/../victim", false},      // lexically ./victim; really deep/victim, which is not there
		"up":       {"n/../../x", false},
		"chain":    {"leak", false},
		"c1":       {"c2/x", false},
		"c2":       {"c1/x", false},
	}
	for name, l := range links {
		if err := os.Symlink(l.to, filepath.Join(f.dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	commit(t, f.dir, "links")
	s, info := f.start(t, Options{})
	outside, err := filepath.EvalSymlinks(t.TempDir()) // on macOS it is under a link
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(outside, "copy")
	if err := errors.Join(os.Mkdir(dst, 0o755), os.WriteFile(filepath.Join(outside, "victim"), []byte("CANARY"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Project(bg, ProjectOptions{Checkpoint: info.Head}, dst); err != nil {
		t.Fatal(err)
	}
	for name, l := range links {
		at := filepath.Join(dst, name)
		if _, err := os.Lstat(at); (err == nil) != l.kept {
			t.Errorf("%s -> %s: kept is %v, want %v", name, l.to, err == nil, l.kept)
		} else if l.kept {
			if real, err := filepath.EvalSymlinks(at); err != nil || !strings.HasPrefix(real, dst+"/") {
				t.Errorf("%s leads to %s, %v", name, real, err)
			}
		}
	}
}

// With pins, a projection is refused when it would miss a change or a check,
// and not for what was there before.
func TestProjectPinnedMisses(t *testing.T) {
	long := strings.Repeat("x", 100<<10) + "\n"
	f := newSessionFixture(t, map[string]string{
		"a_test.go": "check\n", "old.txt": long, "old.bin": "\x00\x01", "vendor/old.txt": long, "big_check": long,
	})
	s, info := f.start(t, Options{})
	o := ProjectOptions{Session: info.SessionID, Checkpoint: info.Head, Pinned: []string{"*_test.go"}, Guarded: []string{"/vendor"}}
	p, err := s.Project(bg, o, t.TempDir())
	if err != nil || p.Omitted[OmitLongLine] != 3 || p.Omitted[OmitBinary] != 1 {
		t.Fatalf("unchanged files: %+v, %v", p, err)
	}
	o.Pinned = append(o.Pinned, "big_check")
	var missed *UntestedError
	dst := t.TempDir()
	if _, err := s.Project(bg, o, dst); !errors.As(err, &missed) || !slices.Equal(missed.Left, []string{"big_check"}) {
		t.Errorf("a check that cannot be copied: %v", err)
	}
	if left := tree(t, dst); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// A guarded file that the session added, changed or removed refuses the run.
// One that came from the owner's branch does not, nor does what cannot be
// copied from there.
func TestProjectGuarded(t *testing.T) {
	c := newApplyFixture(t, map[string]string{"a_test.go": "check\n", "go.mod": "one\n", "vendor/v.go": "older\n", "in/vendor/x.go": "x\n", "a.go": "a\n"}, func(dir string) {
		if err := os.WriteFile(filepath.Join(dir, "vendor/v.go"), []byte("v\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	project := func(pinned ...string) error {
		t.Helper()
		info, err := c.s.Current(bg)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.s.Project(bg, ProjectOptions{Session: info.SessionID, Checkpoint: info.Head, Pinned: pinned, Guarded: []string{"go.mod", "/vendor"}, ModuleVendor: true}, t.TempDir())
		return err
	}
	refused := func(want ...string) {
		t.Helper()
		var untested *UntestedError
		if err := project("*_test.go"); !errors.As(err, &untested) || !slices.Equal(untested.Guarded, want) || len(untested.Left) > 0 {
			t.Errorf("want %q refused: %v", want, err)
		}
		if err := project(); err != nil {
			t.Errorf("without pins: %v", err)
		}
	}
	c.replaceLine(t, "in/vendor/x.go", 1, "y")
	if err := project("*_test.go"); err != nil {
		t.Errorf("a directory that only has the name: %v", err)
	}
	c.replaceLine(t, "go.mod", 1, "two")
	refused("go.mod")
	if err := project("*_test.go", "/go.mod"); err != nil {
		t.Errorf("one that the owner pins: %v", err)
	}
	// The owner commits the same, and a file that no job can have.
	for rel, content := range map[string]string{"go.mod": "two\n", "logo.png": "\x89PNG\x00\x01", "sub/go.mod": "sub\n", "ws/go.work": "go 1.25\n"} {
		at := filepath.Join(c.f.dir, rel)
		if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o755), os.WriteFile(at, []byte(content), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	commit(t, c.f.dir, "the owner's")
	refused("go.mod")
	if _, err := c.s.Update(bg); err != nil {
		t.Fatal(err)
	}
	if err := project("*_test.go"); err != nil {
		t.Errorf("after the update: %v", err)
	}
	// sub is a module now, so its vendor decides what a task in it calls.
	c.apply(t, "", Change{Op: "create", Path: "sub/vendor/v.go", Text: "package v\n"})
	refused("sub/vendor/v.go")
	c.apply(t, "", Change{Op: "remove", Path: "sub/vendor/v.go", FileTag: c.tag(t, "sub/vendor/v.go")})
	// So does the vendor of a workspace, beside a go.work.
	c.apply(t, "", Change{Op: "create", Path: "ws/vendor/w.go", Text: "package w\n"})
	refused("ws/vendor/w.go")
	c.apply(t, "", Change{Op: "remove", Path: "ws/vendor/w.go", FileTag: c.tag(t, "ws/vendor/w.go")})
	// Taking back what the owner committed is a change, though it is how the
	// session started.
	c.apply(t, "", Change{Op: "remove", Path: "sub/go.mod", FileTag: c.tag(t, "sub/go.mod")})
	refused("sub/go.mod")
	c.apply(t, "", Change{Op: "create", Path: "sub/go.mod", Text: "sub\n"})
	c.replaceLine(t, "go.mod", 1, "one")
	refused("go.mod")
	c.replaceLine(t, "go.mod", 1, "two")
	if err := project("*_test.go"); err != nil {
		t.Errorf("as the owner has it again: %v", err)
	}
	// With the branch moved back past it, the start is what counts.
	gitCmd(t, c.f.dir, "checkout", "-q", "--detach")
	gitCmd(t, c.f.dir, "branch", "-f", "main", "HEAD~2")
	var untested *UntestedError
	if err := project("*_test.go"); !errors.As(err, &untested) || !slices.Equal(untested.Guarded, []string{"go.mod", "sub/go.mod"}) || !slices.Equal(untested.Left, []string{"logo.png"}) {
		t.Errorf("with the branch moved back: %v", err)
	}
	gitCmd(t, c.f.dir, "checkout", "-q", "-B", "main")
	c.apply(t, "", Change{Op: "create", Path: "new/go.mod", Text: "new\n"})
	refused("new/go.mod")
	c.apply(t, "", Change{Op: "remove", Path: "vendor/v.go", FileTag: c.tag(t, "vendor/v.go")})
	refused("new/go.mod", "vendor/v.go")
}

// A withheld file that is guarded is counted and never named.
func TestProjectGuardedNamesNothingWithheld(t *testing.T) {
	f := newSessionFixture(t, map[string]string{"a_test.go": "check\n", "vendor/.env": "A=1\n"})
	s, info := f.start(t, Options{})
	rec, err := s.ensureNamed(bg, info.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	pol, err := s.policy(bg, rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "vendor/.env"), []byte("A=2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commit(t, f.dir, "changed")
	_, err = s.reader().project(bg, pol, gitCmd(t, f.dir, "rev-parse", "HEAD"), rec.Base, rec.Base, globs(t, "*_test.go"), globs(t, "/vendor"), false, t.TempDir())
	var untested *UntestedError
	if !errors.As(err, &untested) || untested.Withheld == 0 || len(untested.Guarded) > 0 || strings.Contains(err.Error(), ".env") {
		t.Errorf("%v", err)
	}
}
