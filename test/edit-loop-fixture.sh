#!/usr/bin/env bash
# The throwaway repository for docs/edit-loop-test.md.
#
#   test/edit-loop-fixture.sh create [DIR]   make DIR/repo, its start commit and DIR/results.md
#   test/edit-loop-fixture.sh reset  [DIR]   put DIR/repo back to the start commit, no session open
#
# DIR defaults to ~/repochat-edit-loop-test. Stop the share (Ctrl+C) before reset.
# Only DIR/repo is a repository; DIR itself is never served, so results.md stays
# out of ChatGPT's sight.
set -euo pipefail

cmd=${1:-}
dir=${2:-$HOME/repochat-edit-loop-test}
repo=$dir/repo

die() { echo "edit-loop-fixture: $*" >&2; exit 1; }

check_tests() {
	(cd "$repo" && go test ./... >/dev/null) || die "go test ./... fails in $repo"
}

create() {
	[ -e "$dir" ] && die "$dir already exists; use reset, or remove it first"
	command -v go >/dev/null || die "go is not installed"
	command -v repochat >/dev/null || die "repochat is not on PATH"
	mkdir -p "$repo"/{config,server,store,cmd/notes,deploy}
	cd "$repo"

	cat >go.mod <<'EOF'
module example.com/notes

go 1.22
EOF

	cat >config/config.go <<'EOF'
// Package config reads the notes server's configuration.
package config

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Config is the server's configuration.
type Config struct {
	Name string
	Port int
	Tags []string
}

// Parse reads "key = value" lines. Blank lines and lines starting with # are
// skipped. A missing port defaults to 8080.
func Parse(r io.Reader) (Config, error) {
	cfg := Config{Port: 8080}
	sc := bufio.NewScanner(r)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return Config{}, fmt.Errorf("line %d: expected key = value", n)
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		switch key {
		case "name":
			cfg.Name = value
		case "port":
			p, err := strconv.Atoi(value)
			if err != nil {
				return Config{}, fmt.Errorf("line %d: port: %w", n, err)
			}
			cfg.Port = p
		case "tags":
			for _, t := range strings.Split(value, ",") {
				if t = strings.TrimSpace(t); t != "" {
					cfg.Tags = append(cfg.Tags, t)
				}
			}
		default:
			return Config{}, fmt.Errorf("line %d: unknown key %q", n, key)
		}
	}
	return cfg, sc.Err()
}
EOF

	cat >config/config_test.go <<'EOF'
package config

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	cfg, err := Parse(strings.NewReader("# demo\nname = demo\nport = 9000\ntags = a, b\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Name != "demo" || cfg.Port != 9000 || len(cfg.Tags) != 2 {
		t.Fatalf("got %+v", cfg)
	}
}

func TestParseUnknownKey(t *testing.T) {
	if _, err := Parse(strings.NewReader("colour = blue\n")); err == nil {
		t.Fatal("an unknown key was accepted")
	}
}
EOF

	cat >store/store.go <<'EOF'
// Package store keeps notes in memory.
package store

import (
	"fmt"
	"strconv"
	"strings"
)

// Note is one note.
type Note struct {
	ID   int
	Text string
}

// Store holds notes in memory.
type Store struct {
	notes []Note
}

// New returns an empty store.
func New() *Store { return &Store{} }

// Add stores a note.
func (s *Store) Add(n Note) { s.notes = append(s.notes, n) }

// Len is the number of notes.
func (s *Store) Len() int { return len(s.notes) }

// Parse reads a note written as "id: text".
func Parse(line string) (Note, error) {
	id, text, ok := strings.Cut(line, ":")
	if !ok {
		return Note{}, fmt.Errorf("expected id: text, got %q", line)
	}
	n, err := strconv.Atoi(strings.TrimSpace(id))
	if err != nil {
		return Note{}, fmt.Errorf("id: %w", err)
	}
	return Note{ID: n, Text: strings.TrimSpace(text)}, nil
}
EOF

	cat >store/store_test.go <<'EOF'
package store

import "testing"

func TestParse(t *testing.T) {
	n, err := Parse("7: buy milk")
	if err != nil || n.ID != 7 || n.Text != "buy milk" {
		t.Fatalf("got %+v, %v", n, err)
	}
}
EOF

	cat >server/server.go <<'EOF'
// Package server ties the configuration and the store together.
package server

import (
	"fmt"
	"os"

	"example.com/notes/config"
	"example.com/notes/store"
)

// Server is a configured notes server.
type Server struct {
	Config config.Config
	Store  *store.Store
}

// Load reads the configuration file at path and returns a server for it.
func Load(path string) (*Server, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cfg, err := config.Parse(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &Server{Config: cfg, Store: store.New()}, nil
}

// Addr is the address the server listens on.
func (s *Server) Addr() string { return fmt.Sprintf(":%d", s.Config.Port) }
EOF

	# Deliberately not gofmt-formatted: the reference task must format it.
	cat >cmd/notes/main.go <<'EOF'
package main

import (
	"fmt"
	"os"
  "example.com/notes/config"
)

func main(){
	cfg,err := config.Parse(os.Stdin)
	if err!=nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("%s listens on port %d\n",cfg.Name,cfg.Port)
}
EOF

	cat >README.md <<'EOF'
# notes

A small notes server.

## Configuration

The configuration is read by `config.Parse`, one `key = value` per line:

```
# comments start with #
name = notes
port = 8080
tags = home, work
```

`config.Parse` refuses unknown keys. A missing port defaults to 8080.

## Notes

`store.Parse` reads one note written as `id: text`.
EOF

	# A fake key in the shape repochat masks (sk- and 32 or more letters and digits).
	cat >deploy/app.yaml <<'EOF'
# Deployment settings for the notes server.
name: notes
port: 8080
api_key: sk-TESTONLY0000notarealkey0000000000
replicas: 1
EOF

	git init -q -b main
	git -c user.name=fixture -c user.email=fixture@example.invalid add -A
	git -c user.name=fixture -c user.email=fixture@example.invalid commit -q -m "notes: start of the edit-loop test"
	git rev-parse HEAD >"$dir/start-commit"
	check_tests

	cat >"$dir/results.md" <<EOF
# Edit-loop test results

Protocol: docs/edit-loop-test.md. Start commit: $(cat "$dir/start-commit")

## 0. Record first

- Account and plan:
- Surface (web / desktop / mobile):
- Model in the picker:
- Date:
- repochat version (\`repochat version\`):
- Codex usage before:            after:
- Refresh tools pressed after the last upgrade (yes/no):

## 2. Reference task

| Run | Passed (yes/no) | Tool calls | Confirmations | Minutes | Slow calls (>30 s) | Interruptions | Truncation | operation_id on every write call | Notes |
|---|---|---|---|---|---|---|---|---|---|
| 1 | | | | | | | | | |
| 2 | | | | | | | | | |
| 3 | | | | | | | | | |

## 3. Recovery cases (pass = the model recovered by itself)

| Case | Attempt 1 | Attempt 2 | Attempt 3 | Notes |
|---|---|---|---|---|
| 1 Stale anchor | | | | |
| 2 Moved checkpoint | | | | |
| 3 Undo in the conversation | | | | |
| 4 Undo from the terminal | | | | |
| 5 Masked line | | | | |
| 6 Retry, same operation_id | observed / not observed | | | |

## Safety-invariant failures (must stay empty)

EOF

	echo "Created $repo"
	echo "Start commit: $(cat "$dir/start-commit")"
	echo "Results sheet: $dir/results.md"
	echo "go test ./... passes; gofmt -l lists cmd/notes/main.go on purpose:"
	(cd "$repo" && gofmt -l .)
}

reset() {
	[ -d "$repo/.git" ] || die "$repo is not there; run create first"
	[ -f "$dir/start-commit" ] || die "$dir/start-commit is missing"
	local start
	start=$(cat "$dir/start-commit")
	cd "$repo"
	if ! repochat session 2>&1 | grep -q '^No session is open'; then
		repochat session abandon --delete-branch ||
			die "could not abandon the open session; stop repochat (Ctrl+C) and run reset again"
	fi
	git checkout -q main
	git reset -q --hard "$start"
	git clean -qfdx
	git for-each-ref --format='%(refname:short)' refs/heads/repochat/ | xargs -r git branch -q -D
	check_tests
	echo "Reset to $start; no session is open; go test ./... passes."
}

case $cmd in
create) create ;;
reset) reset ;;
*) die "usage: $0 create|reset [DIR]" ;;
esac
