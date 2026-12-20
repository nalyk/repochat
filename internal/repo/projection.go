package repo

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// A projection is the copy of one checkpoint that a job gets to work on: the
// files the model may read, with the same values masked, and nothing else.
// The exposure policy decides which files, and maskLine, which every reader
// shares, decides what is masked. It is the input of isolated execution; see
// docs/superpowers/specs/2026-12-20-isolated-execution-design.md.

const (
	projectionVersion    = "repochat-projection-v1"
	maxProjectionBytes   = 1 << 30
	projectionBatchBytes = 64 << 20
)

// Why a file is not in a projection. Callers are given counts, never names.
const (
	OmitWithheld = "withheld"
	OmitBinary   = "binary, or not valid UTF-8"
	OmitUTF16    = "UTF-16 that does not survive re-encoding"
	OmitLongLine = "a line too long to check for secrets"
	OmitTooLarge = "too large"
	OmitLink     = "a symbolic link to something not in the copy"
)

// Projection describes a projection that was written.
type Projection struct {
	Checkpoint string // full commit ID
	// Digest identifies what was written, the policy and the rules of this
	// version: equal digests mean equal copies.
	Digest      string
	Files       []ProjectedFile // sorted by path
	Masked      int             // values masked
	MaskedFiles int             // files they were in
	Omitted     map[string]int  // reason → files left out

	// With ProjectOptions.Pinned: what came from the base commit, and what
	// the session has under those patterns and was left out for it.
	Pinned       []string
	PinnedDigest string
	Replaced     []string // the session changed or removed these
	LeftOut      []string // the session added these
}

// ProjectOptions say what to project.
type ProjectOptions struct {
	// Session is the full ID of the open session; "" does not check it.
	Session string
	// Checkpoint is the full ID of the commit the session is at.
	Checkpoint string
	// Pinned are patterns of files taken from the commit the session started
	// at, whatever the session did to them.
	Pinned []string
	// PinnedToo are more such patterns, when there are any in Pinned. They may
	// match nothing.
	PinnedToo []string
}

// UntestedError refuses a projection with pinned files that would leave out
// something the pinned files are there to check, or one of them.
type UntestedError struct {
	Files    []string // sorted; withheld ones are only counted
	Withheld int
}

func (e *UntestedError) Error() string {
	var what []string
	if n := len(e.Files); n > 0 {
		first := e.Files[:min(n, 10)]
		what = append(what, fmt.Sprintf("%q", first))
		if n > len(first) {
			what = append(what, fmt.Sprintf("%d more", n-len(first)))
		}
	}
	if e.Withheld > 0 {
		what = append(what, fmt.Sprintf("%d withheld file(s)", e.Withheld))
	}
	return "a pinned run would say nothing about " + strings.Join(what, " and ") +
		": each is a pinned file, or was changed since the session started, and cannot be in the job's copy (binary, too large, withheld, a line over 64 KiB, or a link to something not in the copy)"
}

// ProjectedFile is one entry of a projection.
type ProjectedFile struct {
	Path   string
	Mode   string // git's: 100644, 100755, 120000 or 160000 (an empty directory)
	SHA256 string // of the content as written, or of a link's target
	Size   int64
	Masked int
}

// Project writes the projection of the open session's checkpoint into dst, an
// existing empty directory. The checkpoint has to be the one the session is
// at: the rules in force are those of that commit and of now, so an earlier
// one cannot be projected. After an error dst is empty again.
func (s *Sessions) Project(ctx context.Context, o ProjectOptions, dst string) (_ *Projection, err error) {
	checkpoint := o.Checkpoint
	if !objectIDRe.MatchString(checkpoint) {
		return nil, errors.New("a projection needs the full commit ID of a checkpoint")
	}
	pinned, err := CompileGlobs(o.Pinned)
	if err != nil {
		return nil, err
	}
	var too []*Glob
	if len(pinned) > 0 {
		if too, err = CompileGlobs(o.PinnedToo); err != nil {
			return nil, err
		}
	}
	if list, err := os.ReadDir(dst); err != nil || len(list) > 0 {
		return nil, errors.Join(err, errors.New("a projection is written into an existing empty directory"))
	}
	release, err := s.acquire()
	if err != nil {
		return nil, err
	}
	defer release()
	rec, err := s.ensureNamed(ctx, o.Session)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, ErrNoSession
	}
	s.freshPolicy()
	head, _, err := s.chain(ctx, rec)
	if err != nil {
		return nil, err
	}
	if head != checkpoint {
		return nil, errors.New("the session moved: " + checkpoint[:12] + " is not the checkpoint it is at")
	}
	pol, err := s.policy(ctx, rec)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, emptyDir(dst))
		}
	}()
	return s.reader().project(ctx, pol, head, rec.Base, pinned, too, dst)
}

// Base returns a file as it was in the commit the open session started at,
// with that commit's ID. A file that the policy withholds, or that is not a
// regular file, is an error; one that is not there is fs.ErrNotExist.
func (s *Sessions) Base(ctx context.Context, session, rel string) (data []byte, commit string, err error) {
	release, err := s.acquire()
	if err != nil {
		return nil, "", err
	}
	defer release()
	rec, err := s.ensureNamed(ctx, session)
	if err != nil {
		return nil, "", err
	}
	if rec == nil {
		return nil, "", ErrNoSession
	}
	s.freshPolicy()
	pol, err := s.policy(ctx, rec)
	if err != nil {
		return nil, "", err
	}
	data, err = s.reader().committed(ctx, pol, rec.Base, rel)
	return data, rec.Base, err
}

// Next is Base for the session that would be started now: the file as the
// commit of the owner's checkout has it.
func (s *Sessions) Next(ctx context.Context, rel string) (data []byte, commit string, err error) {
	if commit, _, err = s.owner.gitText(ctx, "rev-parse", "--verify", "-q", "HEAD^{commit}"); err != nil {
		return nil, "", err
	}
	if !objectIDRe.MatchString(commit) {
		return nil, "", errors.New("the repository has no commit yet")
	}
	pol, err := s.owner.Policy(ctx)
	if err != nil {
		return nil, "", err
	}
	data, err = s.owner.committed(ctx, pol, commit, rel)
	return data, commit, err
}

func (r *Repo) committed(ctx context.Context, pol *Policy, commit, rel string) (data []byte, err error) {
	entries, err := r.treeEntries(ctx, commit, rel)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("%s: %w in commit %.12s", rel, fs.ErrNotExist, commit)
	}
	if err := pol.Prime(ctx, []string{rel}); err != nil {
		return nil, err
	}
	if pol.Check(rel) != "" {
		return nil, fmt.Errorf("%s is withheld by the exposure rules", rel)
	}
	if e := entries[0]; e.path != rel || e.mode != "100644" && e.mode != "100755" || e.size > maxRevBlobBytes {
		return nil, fmt.Errorf("%s is not a regular file of a usable size", rel)
	}
	err = r.blobs(ctx, entries[:1], func(_ treeEntry, b []byte) error {
		data = bytes.Clone(b)
		return nil
	})
	return data, err
}

// Owner names the repository as its state on this machine does.
func (s *Sessions) Owner() string { return s.owner.ID }

// MaskOutput makes a program's output fit to be shown: it masks what the
// readers mask. A line that is too long to check is replaced by a note.
func (s *Sessions) MaskOutput(ctx context.Context, out []byte) (_ []byte, masked int, err error) {
	st := s.owner.red.NewState()
	br := bufio.NewReaderSize(bytes.NewReader(out), 64<<10)
	var b bytes.Buffer
	for {
		line, n, cut, key, err := readLongLine(ctx, br)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, 0, err
		}
		if n > 0 {
			ml := maskLine(st, line, cut, key)
			if cut {
				fmt.Fprintf(&b, "[a line of %s, too long to check for secrets]", humanSize(int64(n)))
			} else {
				b.WriteString(ml.text)
			}
			b.WriteByte('\n')
		}
		if err != nil {
			return b.Bytes(), st.Count(), nil
		}
	}
}

func emptyDir(dir string) error {
	list, err := os.ReadDir(dir)
	for _, e := range list {
		err = errors.Join(err, os.RemoveAll(filepath.Join(dir, e.Name())))
	}
	return err
}

// treeEntry is one line of git ls-tree -r -l.
type treeEntry struct {
	mode, oid, path string
	size            int64
}

// project copies commit's files into dst, except that those matching pinned
// or too are base's.
func (r *Repo) project(ctx context.Context, pol *Policy, commit, base string, pinned, too []*Glob, dst string) (*Projection, error) {
	entries, err := r.treeEntries(ctx, commit)
	if err != nil {
		return nil, err
	}
	fixed, own := map[string]bool{}, map[string]treeEntry{}
	before := map[string]treeEntry{} // base's files, with pinned ones only
	all := slices.Concat(pinned, too)
	if len(pinned) > 0 {
		kept := entries[:0]
		for _, e := range entries {
			if matchAny(all, e.path) {
				own[e.path] = e
			} else {
				kept = append(kept, e)
			}
		}
		was, err := r.treeEntries(ctx, base)
		if err != nil {
			return nil, err
		}
		for _, e := range was {
			before[e.path] = e
			if matchAny(all, e.path) {
				fixed[e.path] = true
				kept = append(kept, e)
			}
		}
		entries = kept
	}
	paths := make([]string, len(entries))
	for i, e := range entries {
		paths[i] = e.path
	}
	if err := pol.Prime(ctx, paths); err != nil {
		return nil, fmt.Errorf(".repochatignore could not be evaluated (%w); refusing to copy files without the policy it defines", err)
	}
	p := &Projection{Checkpoint: commit, Omitted: map[string]int{}}
	if len(pinned) > 0 {
		if err := p.compare(ctx, pol, entries, fixed, own); err != nil {
			return nil, err
		}
	}
	// What is left out matters to a pinned run when it is one of the owner's
	// checks, or when the session may have put something there to be missed.
	untested := &UntestedError{}
	omit := func(e treeEntry, why string) {
		p.Omitted[why]++
		if was := before[e.path]; len(pinned) == 0 || was.oid == e.oid && was.mode == e.mode && !matchAny(pinned, e.path) {
			return
		}
		if why == OmitWithheld {
			untested.Withheld++
		} else {
			untested.Files = append(untested.Files, e.path)
		}
	}
	var files, links []treeEntry
	var total int64
	for _, e := range entries {
		switch {
		case pol.Check(e.path) != "":
			omit(e, OmitWithheld)
		case e.mode == "160000":
			if err := os.MkdirAll(filepath.Join(dst, filepath.FromSlash(e.path)), 0o755); err != nil {
				return nil, err
			}
			p.add(e, nil, 0)
		case e.size > maxRevBlobBytes:
			omit(e, OmitTooLarge)
		case e.mode == "120000":
			links = append(links, e)
		case e.mode == "100644" || e.mode == "100755":
			files = append(files, e)
			total += e.size
		default:
			return nil, fmt.Errorf("a file has the mode %s, which repochat does not know", SanitizeLine(e.mode))
		}
	}
	if total > maxProjectionBytes {
		return nil, fmt.Errorf("the files come to %s; at most %s can be copied for a job", humanSize(total), humanSize(maxProjectionBytes))
	}

	// A link is created after all files, so that none is written through one.
	err = r.blobs(ctx, files, func(e treeEntry, data []byte) error {
		out, masked, why, err := r.projectText(ctx, data)
		if err != nil {
			return err
		}
		if why != "" {
			omit(e, why)
			return nil
		}
		perm := os.FileMode(0o644)
		if e.mode == "100755" {
			perm = 0o755
		}
		if fixed[e.path] {
			perm &^= 0o222
		}
		to := filepath.Join(dst, filepath.FromSlash(e.path))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if err != nil {
			return err
		}
		_, err = f.Write(out)
		p.add(e, out, masked)
		return errors.Join(err, f.Chmod(perm), f.Close())
	})
	if err != nil {
		return nil, err
	}
	lost, err := r.projectLinks(ctx, p, links, dst)
	if err != nil {
		return nil, err
	}
	for _, e := range lost {
		omit(e, OmitLink)
	}
	if len(untested.Files) > 0 || untested.Withheld > 0 {
		sort.Strings(untested.Files)
		return nil, untested
	}
	sort.Slice(p.Files, func(i, j int) bool { return p.Files[i].Path < p.Files[j].Path })
	p.Digest = p.digest(p.Files, pol.hash, r.red.Enabled())
	if len(pinned) > 0 {
		var files []ProjectedFile
		checks := false
		for _, f := range p.Files {
			if fixed[f.Path] {
				checks = checks || matchAny(pinned, f.Path)
				files = append(files, f)
				p.Pinned = append(p.Pinned, f.Path)
			}
		}
		if !checks {
			return nil, errors.New("no file of the commit the session started at matches the pinned patterns")
		}
		p.PinnedDigest = p.digest(files, pol.hash, r.red.Enabled())
	}
	return p, nil
}

// compare lists what the session did to the pinned files. Withheld ones are
// never named.
func (p *Projection) compare(ctx context.Context, pol *Policy, entries []treeEntry, fixed map[string]bool, own map[string]treeEntry) error {
	added := make([]string, 0, len(own))
	for rel := range own {
		if !fixed[rel] {
			added = append(added, rel)
		}
	}
	sort.Strings(added)
	if err := pol.Prime(ctx, added); err != nil {
		return err
	}
	for _, rel := range added {
		if pol.Check(rel) == "" {
			p.LeftOut = append(p.LeftOut, rel)
		}
	}
	for _, e := range entries {
		if o := own[e.path]; fixed[e.path] && (o.oid != e.oid || o.mode != e.mode) && pol.Check(e.path) == "" {
			p.Replaced = append(p.Replaced, e.path)
		}
	}
	return nil
}

func (p *Projection) add(e treeEntry, content []byte, masked int) {
	sum := sha256.Sum256(content)
	p.Files = append(p.Files, ProjectedFile{Path: e.path, Mode: e.mode, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(content)), Masked: masked})
	if p.Masked += masked; masked > 0 {
		p.MaskedFiles++
	}
}

// digest hashes every field with its length, so that no two different
// manifests are the same bytes.
func (p *Projection) digest(files []ProjectedFile, policy string, masking bool) string {
	h := sha256.New()
	field := func(s string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		io.WriteString(h, s)
	}
	field(projectionVersion)
	field(policy)
	field(strconv.FormatBool(masking))
	for _, f := range files {
		field(f.Path)
		field(f.Mode)
		field(f.SHA256)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// projectLinks creates the links that lead to something in the copy, and
// returns the others. One that
// leads to another link waits for that one; a circle leads nowhere.
func (r *Repo) projectLinks(ctx context.Context, p *Projection, links []treeEntry, dst string) (lost []treeEntry, err error) {
	there := map[string]bool{}
	add := func(rel string) {
		for ; rel != "." && !there[rel]; rel = path.Dir(rel) {
			there[rel] = true
		}
	}
	for _, f := range p.Files {
		add(f.Path)
	}
	type link struct {
		treeEntry
		target string
	}
	var left []link
	err = r.blobs(ctx, links, func(e treeEntry, data []byte) error {
		left = append(left, link{e, string(data)})
		return nil
	})
	if err != nil {
		return nil, err
	}
	made := map[string]string{} // path → target
	for again := true; again; {
		again = false
		var wait []link
		for _, l := range left {
			if !leadsInside(l.path, l.target, there, made) {
				wait = append(wait, l)
				continue
			}
			at := filepath.Join(dst, filepath.FromSlash(l.path))
			if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
				return nil, err
			}
			if err := os.Symlink(l.target, at); err != nil {
				return nil, err
			}
			p.add(l.treeEntry, []byte(l.target), 0)
			made[l.path] = l.target
			add(l.path)
			again = true
		}
		left = wait
	}
	for _, l := range left {
		lost = append(lost, l.treeEntry)
	}
	return lost, nil
}

// leadsInside follows the target of the link at rel as the kernel would: each
// name in turn, through the links already made. Every step has to be in the
// copy, so that no ".." after a link to a directory leads out of it. The copy's
// own root does not count as a target.
func leadsInside(rel, target string, there map[string]bool, made map[string]string) bool {
	if target == "" || path.IsAbs(target) {
		return false
	}
	at := path.Dir(rel)
	left := strings.Split(target, "/")
	for followed := 0; len(left) > 0; {
		name := left[0]
		left = left[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			if at == "." {
				return false
			}
			at = path.Dir(at)
			continue
		}
		next := path.Join(at, name)
		if !there[next] {
			return false
		}
		to, isLink := made[next]
		if !isLink {
			at = next
			continue
		}
		if followed++; followed > 40 { // the kernel's own limit
			return false
		}
		left = append(strings.Split(to, "/"), left...)
	}
	return at != "."
}

// projectText returns content with the values masked that the reader masks,
// and every other byte as it was. omit is the reason why it cannot be in a
// projection, or "".
func (r *Repo) projectText(ctx context.Context, content []byte) (out []byte, masked int, omit string, err error) {
	text := content
	utf16le := false
	isUTF16 := hasUTF16BOM(content)
	if isUTF16 {
		utf16le = content[0] == 0xFF
		if len(content) > maxUTF16Bytes {
			return nil, 0, OmitTooLarge, nil
		}
		text = []byte(decodeUTF16(content))
		if !bytes.Equal(encodeUTF16(text, utf16le), content) {
			return nil, 0, OmitUTF16, nil
		}
	}
	if !utf8.Valid(text) || bytes.IndexByte(text, 0) >= 0 {
		return nil, 0, OmitBinary, nil
	}
	br := bufio.NewReaderSize(bytes.NewReader(text), 64<<10)
	st := r.red.NewState()
	buf := make([]byte, 0, len(text))
	for pos := 0; ; {
		if ctx.Err() != nil {
			return nil, 0, "", ctx.Err()
		}
		line, n, cut, key, rerr := readLongLine(ctx, br)
		if n > 0 {
			if cut {
				return nil, 0, OmitLongLine, nil
			}
			raw := text[pos : pos+n]
			pos += n
			body := strings.TrimSuffix(string(line), "\r")
			if ml := maskLine(st, line, false, key); ml.text != body {
				buf = append(buf, ml.text...)
				raw = raw[len(body):] // the line's ending
			}
			buf = append(buf, raw...)
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, 0, "", rerr
		}
	}
	masked = st.Count()
	if masked == 0 && bytes.Equal(buf, text) {
		return content, 0, "", nil
	}
	if isUTF16 {
		buf = encodeUTF16(buf, utf16le)
	}
	return buf, masked, "", nil
}

// encodeUTF16 is the reverse of decodeUTF16, byte order mark included.
func encodeUTF16(text []byte, little bool) []byte {
	var order binary.AppendByteOrder = binary.BigEndian
	if little {
		order = binary.LittleEndian
	}
	out := order.AppendUint16(make([]byte, 0, 2+2*len(text)), 0xFEFF)
	for _, u := range utf16.Encode([]rune(string(text))) {
		out = order.AppendUint16(out, u)
	}
	return out
}

// treeEntries lists the files of a commit, or of the given paths in it.
func (r *Repo) treeEntries(ctx context.Context, commit string, paths ...string) ([]treeEntry, error) {
	tree, err := r.git(ctx, 256<<20, append([]string{"ls-tree", "-r", "-l", "-z", "--full-tree", commit, "--"}, paths...)...)
	if err != nil {
		return nil, fmt.Errorf("cannot list the checkpoint's files: %w", err)
	}
	var out []treeEntry
	for _, rec := range strings.Split(strings.TrimSuffix(string(tree), "\x00"), "\x00") {
		if rec == "" {
			continue
		}
		meta, name, ok := strings.Cut(rec, "\t")
		f := strings.Fields(meta)
		bad := errors.New("unexpected output from git ls-tree; refusing to continue")
		if !ok || len(f) != 4 || name == "" || !objectIDRe.MatchString(f[2]) {
			return nil, bad
		}
		e := treeEntry{mode: f[0], oid: f[2], path: name}
		if f[1] == "blob" {
			if e.size, err = strconv.ParseInt(f[3], 10, 64); err != nil {
				return nil, bad
			}
		} else if f[1] != "commit" || f[0] != "160000" {
			return nil, bad
		}
		if out = append(out, e); len(out) > maxFilesetEntries {
			return nil, fmt.Errorf("the repository has more than %d files; repochat refuses to copy part of it", maxFilesetEntries)
		}
	}
	return out, nil
}

// blobs calls f with the content of each entry, in order, reading a limited
// amount at a time.
func (r *Repo) blobs(ctx context.Context, entries []treeEntry, f func(treeEntry, []byte) error) error {
	for len(entries) > 0 {
		var ask bytes.Buffer
		n, size := 0, int64(0)
		for n < len(entries) && (n == 0 || size+entries[n].size <= projectionBatchBytes) {
			size += entries[n].size
			ask.WriteString(entries[n].oid + "\n")
			n++
		}
		const header = 128 // an object ID, a type, a size and two newlines
		out, err := r.gitInput(ctx, ask.Bytes(), int(size)+n*header, "cat-file", "--batch")
		if err != nil {
			return err
		}
		for _, e := range entries[:n] {
			want := fmt.Sprintf("%s blob %d\n", e.oid, e.size)
			end := len(want) + int(e.size)
			if !bytes.HasPrefix(out, []byte(want)) || len(out) <= end || out[end] != '\n' {
				return errors.New("a file of the checkpoint cannot be read (the object may be missing from a shallow or partial clone)")
			}
			if err := f(e, out[len(want):end]); err != nil {
				return err
			}
			out = out[end+1:]
		}
		entries = entries[n:]
	}
	return nil
}
