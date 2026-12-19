// Package test checks install.sh against a local stand-in for GitHub.
package test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// stand is a fake GitHub and a PATH on which curl reaches it.
type stand struct {
	files map[string][]byte // URL path → body
	tag   string            // latest release, "" for none
	home  string
	bin   string // first on PATH
}

const releases = "/nalyk/repochat/releases"

func newStand(t *testing.T) (*stand, func(env ...string) (string, error)) {
	t.Helper()
	s := &stand{files: map[string][]byte{}, home: t.TempDir(), bin: t.TempDir()}
	github := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == releases+"/latest" && s.tag != "":
			http.Redirect(w, r, releases+"/tag/"+s.tag, http.StatusFound)
		case r.URL.Path == releases+"/latest":
			http.Redirect(w, r, releases, http.StatusFound)
		case r.URL.Path == releases || strings.HasPrefix(r.URL.Path, releases+"/tag/"):
		default:
			body, ok := s.files[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Write(body)
		}
	})
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Fatal("curl is required for this test")
	}
	s.tool(t, "go", `echo "go must not run here" >&2; exit 98`)
	return s, func(env ...string) (string, error) {
		// Started only now, when the test has finished filling in s.
		srv := httptest.NewServer(github)
		defer srv.Close()
		// The script insists on https://github.com; this curl sends exactly that
		// host to the stand-in, refuses any other, and drops the two TLS options.
		s.tool(t, "curl", fmt.Sprintf(`
n=$#
while [ "$n" -gt 0 ]; do
	a=$1; shift; n=$((n - 1))
	case $a in
	--proto) shift; n=$((n - 1)) ;;
	--tlsv1.2) ;;
	--retry) shift; n=$((n - 1)) ;;
	https://github.com/*) set -- "$@" "%s/${a#https://github.com/}" ;;
	http*) echo "unexpected URL $a" >&2; exit 99 ;;
	*) set -- "$@" "$a" ;;
	esac
done
exec %q "$@"`, srv.URL, curl))
		cmd := exec.Command("sh")
		script, err := os.Open("../install.sh")
		if err != nil {
			t.Fatal(err)
		}
		defer script.Close()
		cmd.Stdin = script // as in curl | sh
		cmd.Dir = s.home
		cmd.Env = append([]string{"HOME=" + s.home, "PATH=" + s.bin + ":/usr/bin:/bin"}, env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
}

func (s *stand) tool(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// fakeRepochat answers the two commands the script uses.
const fakeRepochat = `#!/bin/sh
case $1 in
version) echo "repochat %s" ;;
install) mkdir -p "$3" && cp "$0" "$3/repochat" && echo "installed $3/repochat" ;;
esac
`

func (s *stand) release(t *testing.T, tag string) (archive string) {
	t.Helper()
	name := fmt.Sprintf("repochat-%s-%s-%s", tag, runtime.GOOS, runtime.GOARCH)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := fmt.Sprintf(fakeRepochat, tag)
	if err := tw.WriteHeader(&tar.Header{Name: name + "/repochat", Mode: 0o755, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	tw.Write([]byte(body))
	tw.Close()
	gz.Close()
	base := releases + "/download/" + tag + "/"
	s.files[base+name+".tar.gz"] = buf.Bytes()
	s.files[base+"SHA256SUMS.txt"] = fmt.Appendf(nil, "%s  other.tar.gz\n%x  %s.tar.gz\n",
		strings.Repeat("0", 64), sha256.Sum256(buf.Bytes()), name)
	return base + name + ".tar.gz"
}

func (s *stand) installed(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "repochat"))
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInstallLatestRelease(t *testing.T) {
	s, run := newStand(t)
	s.tag = "v1.2.3"
	s.release(t, "v1.2.3")
	out, err := run()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(s.installed(t, filepath.Join(s.home, ".local/bin")), "v1.2.3") || !strings.Contains(out, "Checksum verified") {
		t.Errorf("v1.2.3 is not installed:\n%s", out)
	}
}

func TestInstallChosenVersionAndDirectory(t *testing.T) {
	s, run := newStand(t)
	s.tag = "v2.0.0"
	s.release(t, "v2.0.0")
	s.release(t, "v1.0.0")
	dir := filepath.Join(s.home, "a dir")
	out, err := run("REPOCHAT_VERSION=v1.0.0", "REPOCHAT_INSTALL_DIR="+dir)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(s.installed(t, dir), "v1.0.0") {
		t.Errorf("v1.0.0 is not in %s:\n%s", dir, out)
	}
}

// Nothing is installed, and Go is never used instead, when a release exists
// but cannot be verified or fetched.
func TestInstallRefuses(t *testing.T) {
	for _, tc := range []struct {
		name, env, want string
		break_          func(s *stand, archive, sums string)
	}{
		{"changed archive", "", "checksum mismatch", func(s *stand, a, _ string) { s.files[a] = append(s.files[a], 0) }},
		{"archive not listed", "", "does not list", func(s *stand, _, sums string) { s.files[sums] = []byte("00  other.tar.gz\n") }},
		{"no checksums", "", "cannot download the checksums", func(s *stand, _, sums string) { delete(s.files, sums) }},
		{"no archive for this machine", "", "cannot download repochat-", func(s *stand, a, _ string) { delete(s.files, a) }},
		{"unknown version", "REPOCHAT_VERSION=v9.9.9", "cannot download", nil},
		{"path in the version", "REPOCHAT_VERSION=v1/../../x", "not a release tag", nil},
		{"not a tag", "REPOCHAT_VERSION=main", "not a release tag", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, run := newStand(t)
			s.tag = "v1.2.3"
			archive := s.release(t, "v1.2.3")
			if tc.break_ != nil {
				tc.break_(s, archive, releases+"/download/v1.2.3/SHA256SUMS.txt")
			}
			old := filepath.Join(s.home, ".local/bin")
			os.MkdirAll(old, 0o755)
			os.WriteFile(filepath.Join(old, "repochat"), []byte("older"), 0o755)
			out, err := run(tc.env)
			if err == nil || !strings.Contains(out, tc.want) {
				t.Errorf("want a refusal with %q, got %v:\n%s", tc.want, err, out)
			}
			if got := s.installed(t, old); got != "older" {
				t.Errorf("the installed copy was touched: %q", got)
			}
		})
	}
}

func TestInstallBuildsFromSourceWithoutARelease(t *testing.T) {
	s, run := newStand(t)
	s.tool(t, "go", `
case $1 in
version) echo "go version go1.25.5 any/any" ;;
install)
	[ "$2" = github.com/nalyk/repochat@latest ] || exit 97
	[ -z "${GOOS:-}${GOARCH:-}" ] || exit 96
	mkdir -p "$GOBIN" && cat >"$GOBIN/repochat" <<'EOF' && chmod +x "$GOBIN/repochat"
`+fmt.Sprintf(fakeRepochat, "built")+`EOF
	;;
esac`)
	out, err := run("GOOS=plan9", "GOARCH=mips", "GOBIN=/nonexistent")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "no published release yet") || !strings.Contains(s.installed(t, filepath.Join(s.home, ".local/bin")), "built") {
		t.Errorf("not built from source:\n%s", out)
	}
}

// Every prefix that ends at a line break must do nothing: that is what a
// download cut short gives to sh.
func TestInstallCutShortDoesNothing(t *testing.T) {
	src, err := os.ReadFile("../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(src), "\n")
	for len(lines) > 0 && !strings.HasPrefix(lines[len(lines)-1], "main ") {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		t.Fatal("the script does not end by calling main")
	}
	home := t.TempDir()
	for i := 1; i < len(lines); i++ {
		cmd := exec.Command("sh")
		cmd.Stdin = strings.NewReader(strings.Join(lines[:i], ""))
		cmd.Env = []string{"HOME=" + home, "PATH=/nonexistent"}
		cmd.Dir = home
		out, _ := cmd.Output() // a syntax error is fine; running a step is not
		if len(out) > 0 {
			t.Fatalf("the first %d lines print %q", i, out)
		}
	}
	if entries, _ := os.ReadDir(home); len(entries) > 0 {
		t.Errorf("a cut script left %v", entries)
	}
}
