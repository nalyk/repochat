// Package jobs holds what isolated execution decides before and after a
// program runs: which tasks the owner declared, what exactly one approval
// covers, and that it starts at most one job.
//
// EXPERIMENTAL. The design:
// docs/superpowers/specs/2026-12-20-isolated-execution-design.md.
package jobs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nalyk/repochat/internal/repo"
)

// TasksFile is where a repository declares its tasks. It is read from the
// commit a session started at, never from the session's own files.
const TasksFile = ".repochat/tasks.toml"

const (
	maxTasksFile   = 64 << 10
	defaultTimeout = 10 * time.Minute
	maxTimeout     = 30 * time.Minute
	maxValues      = 50 // values of one argument
)

// Network profiles. Neither reaches anything outside the job.
const (
	NetworkNone     = "none"
	NetworkJobLocal = "job-local"
)

// Task is one declared task.
type Task struct {
	Name    string
	Argv    []string // an element "{name}" stands for the values of an argument
	Network string
	Timeout time.Duration
	// Pinned are patterns, as in .repochatignore, of files that a pinned run
	// takes from the commit the session started at: "*_test.go" at any depth,
	// "/go.mod" at the root. Without any the task has no pinned run.
	Pinned []string
	// Required: finish_session merges only a checkpoint on which the pinned
	// run of this task, with its default arguments, has completed.
	Required bool
	// Modules: the job gets the modules that go.sum names, from this
	// computer's module cache. Without it only vendor has any.
	Modules bool
	Args    map[string]Arg
}

// Arg is a typed argument of a task.
type Arg struct {
	Type    string
	Default []string
}

// argTypes are the validators an argument can name. They are here and not in
// the file, so that a repository cannot loosen one.
var argTypes = map[string]func(string) error{"go-packages": goPackages}

var (
	nameRe       = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	placeholder  = regexp.MustCompile(`^\{([a-z][a-z0-9-]*)\}$`)
	goPackagesRe = regexp.MustCompile(`^\./(?:\.\.\.|[A-Za-z0-9_-][A-Za-z0-9_.-]*(?:/[A-Za-z0-9_-][A-Za-z0-9_.-]*)*(?:/\.\.\.)?)$`)
	pinnedRe     = regexp.MustCompile(`^[A-Za-z0-9_.*/-]+$`)
)

// goPackages accepts a package pattern inside the repository: ./..., ./dir or
// ./dir/... . No element starts with a dot, so none leads out or to .git.
func goPackages(v string) error {
	if len(v) > 400 || !goPackagesRe.MatchString(v) || strings.Contains(strings.TrimSuffix(v, "/..."), "..") && v != "./..." {
		return errors.New("give packages of this repository as ./..., ./dir or ./dir/...")
	}
	return nil
}

// ParseTasks reads a tasks file. It accepts the part of TOML that the file
// needs (tables, strings, arrays of strings) and refuses everything it does
// not know, so that nothing in an accepted file goes unnoticed.
func ParseTasks(data []byte) (map[string]*Task, error) {
	if len(data) > maxTasksFile {
		return nil, fmt.Errorf("%s is larger than %d KiB", TasksFile, maxTasksFile>>10)
	}
	tables, err := parseTOML(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s, %w", TasksFile, err)
	}
	tasks := map[string]*Task{}
	for _, t := range tables {
		fail := func(format string, a ...any) error {
			return fmt.Errorf("%s, line %d: %s", TasksFile, t.line, fmt.Sprintf(format, a...))
		}
		one := func(key, otherwise string) (string, error) {
			v, ok := t.take(key)
			if !ok {
				return otherwise, nil
			}
			if v.list {
				return "", fail("%s is one string", key)
			}
			return v.s[0], nil
		}
		many := func(key string) ([]string, error) {
			v, ok := t.take(key)
			if ok && !v.list {
				return nil, fail("%s is a list of strings", key)
			}
			return v.s, nil
		}
		for _, n := range t.name[min(1, len(t.name)):] {
			if !nameRe.MatchString(n) {
				return nil, fail("%q is not a name: use lower-case letters, digits and hyphens", n)
			}
		}
		switch {
		case len(t.name) == 2 && t.name[0] == "task":
			task := &Task{Name: t.name[1], Args: map[string]Arg{}}
			if task.Argv, err = many("argv"); err != nil {
				return nil, err
			}
			if len(task.Argv) == 0 || !nameRe.MatchString(task.Argv[0]) {
				return nil, fail("argv starts with the name of a tool, such as go")
			}
			if task.Network, err = one("network", NetworkNone); err != nil {
				return nil, err
			}
			if task.Network != NetworkNone && task.Network != NetworkJobLocal {
				return nil, fail("network is %q or %q", NetworkNone, NetworkJobLocal)
			}
			limit, err := one("timeout", defaultTimeout.String())
			if err != nil {
				return nil, err
			}
			if task.Timeout, err = time.ParseDuration(limit); err != nil || task.Timeout < time.Second || task.Timeout > maxTimeout {
				return nil, fail("timeout is a time such as 10m, from 1s to %v", maxTimeout)
			}
			if task.Pinned, err = many("pinned"); err != nil {
				return nil, err
			}
			for _, p := range task.Pinned {
				rel := strings.TrimPrefix(p, "/")
				if _, err := repo.CompileGlob(p); err != nil || !pinnedRe.MatchString(p) || path.Clean(rel) != rel || path.IsAbs(rel) || strings.HasPrefix(rel, "..") {
					return nil, fail("%q is not a pattern of files in this repository", p)
				}
			}
			merge, err := one("merge", "optional")
			if err != nil {
				return nil, err
			}
			if task.Required = merge == "required"; !task.Required && merge != "optional" {
				return nil, fail("merge is %q or %q", "optional", "required")
			}
			if task.Required && len(task.Pinned) == 0 {
				return nil, fail("a task that a merge requires names its pinned files")
			}
			modules, err := one("modules", "vendor")
			if err != nil {
				return nil, err
			}
			if task.Modules = modules == "cache"; !task.Modules && modules != "vendor" {
				return nil, fail("modules is %q or %q", "vendor", "cache")
			}
			if task.Modules && task.Argv[0] != "go" {
				return nil, fail("modules is for a task that runs go")
			}
			tasks[task.Name] = task
		case len(t.name) == 4 && t.name[0] == "task" && t.name[2] == "args":
			task := tasks[t.name[1]]
			if task == nil {
				return nil, fail("[task.%s] has to come first", t.name[1])
			}
			var arg Arg
			if arg.Type, err = one("type", ""); err != nil {
				return nil, err
			}
			check := argTypes[arg.Type]
			if check == nil {
				return nil, fail("%q is not a type of argument", arg.Type)
			}
			if v, ok := t.take("default"); ok {
				arg.Default = v.s
			}
			for _, v := range arg.Default {
				if err := check(v); err != nil {
					return nil, fail("default %q: %v", v, err)
				}
			}
			task.Args[t.name[3]] = arg
		default:
			return nil, fail("[%s] is not a table of this file", strings.Join(t.name, "."))
		}
		for k := range t.values {
			return nil, fail("%s is not a setting here", k)
		}
	}
	for _, t := range tasks {
		if _, err := t.Command(nil); t.Required && err != nil {
			return nil, fmt.Errorf("%s: task %s is required for a merge, so every argument needs a default: %w", TasksFile, t.Name, err)
		}
		used := map[string]bool{}
		for _, a := range t.Argv[1:] {
			if m := placeholder.FindStringSubmatch(a); m != nil {
				if _, ok := t.Args[m[1]]; !ok {
					return nil, fmt.Errorf("%s: task %s uses {%s} and does not declare it", TasksFile, t.Name, m[1])
				}
				used[m[1]] = true
			} else if strings.ContainsAny(a, "{}") {
				return nil, fmt.Errorf("%s: task %s has %q in argv; an argument stands alone, as \"{name}\"", TasksFile, t.Name, a)
			}
		}
		for name := range t.Args {
			if !used[name] {
				return nil, fmt.Errorf("%s: task %s declares the argument %s and does not use it", TasksFile, t.Name, name)
			}
		}
	}
	return tasks, nil
}

// Command fills in the arguments and returns the final list.
func (t *Task) Command(args map[string][]string) ([]string, error) {
	for name := range args {
		if _, ok := t.Args[name]; !ok {
			return nil, fmt.Errorf("the task %s has no argument %q", t.Name, name)
		}
	}
	var out []string
	for _, a := range t.Argv {
		m := placeholder.FindStringSubmatch(a)
		if m == nil {
			out = append(out, a)
			continue
		}
		arg := t.Args[m[1]]
		values, given := args[m[1]]
		if !given {
			values = arg.Default
		}
		if len(values) == 0 || len(values) > maxValues {
			return nil, fmt.Errorf("the argument %s needs 1 to %d values", m[1], maxValues)
		}
		for _, v := range values {
			if err := argTypes[arg.Type](v); err != nil {
				return nil, fmt.Errorf("the argument %s: %w", m[1], err)
			}
		}
		out = append(out, values...)
	}
	return out, nil
}

// Digest identifies everything the task declares.
func (t *Task) Digest() string {
	e := encoder{}
	e.text("repochat-task-v1")
	e.text(t.Name)
	e.list(t.Argv)
	e.text(t.Network)
	e.text(t.Timeout.String())
	e.list(t.Pinned)
	e.text(fmt.Sprint(t.Required))
	e.text(fmt.Sprint(t.Modules))
	var names []string
	for n := range t.Args {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		e.text(n)
		e.text(t.Args[n].Type)
		e.list(t.Args[n].Default)
	}
	return digest(e.b)
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type tomlValue struct {
	s    []string
	list bool
}

type tomlTable struct {
	name   []string
	line   int
	values map[string]tomlValue
}

func (t *tomlTable) take(key string) (tomlValue, bool) {
	v, ok := t.values[key]
	delete(t.values, key)
	return v, ok
}

var (
	tomlHeader = regexp.MustCompile(`^\[([A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)*)\]`)
	tomlKey    = regexp.MustCompile(`^([A-Za-z0-9_-]+)[ \t]*=[ \t]*`)
	// A string without control characters; only \" and \\ are escapes.
	tomlString = regexp.MustCompile(`^(?:"((?:[^"\\\x00-\x1f\x7f]|\\["\\])*)"|'([^'\x00-\x1f\x7f]*)')`)
	tomlSpace  = regexp.MustCompile(`^[ \t]*(?:#[^\r\n]*)?`)
	tomlEnd    = regexp.MustCompile(`^(?:\r?\n|$)`)
)

func parseTOML(s string) ([]*tomlTable, error) {
	if !utf8.ValidString(s) {
		return nil, errors.New("the file is not valid UTF-8")
	}
	all := len(s)
	src := s
	fail := func(what string) error {
		return fmt.Errorf("line %d: %s", 1+strings.Count(src[:all-len(s)], "\n"), what)
	}
	eat := func(re *regexp.Regexp) []string {
		m := re.FindStringSubmatch(s)
		if m != nil {
			s = s[len(m[0]):]
		}
		return m
	}
	// skip passes over space and comments, and over line ends when lines is set.
	skip := func(lines bool) {
		for eat(tomlSpace); lines && s != "" && eat(tomlEnd) != nil; {
			eat(tomlSpace)
		}
	}
	str := func() (string, bool) {
		m := eat(tomlString)
		if m == nil {
			return "", false
		}
		return strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(m[1]) + m[2], true
	}
	var tables []*tomlTable
	seen := map[string]bool{}
	for skip(true); s != ""; skip(true) {
		if m := eat(tomlHeader); m != nil {
			if seen[m[1]] {
				return nil, fail("[" + m[1] + "] is there twice")
			}
			seen[m[1]] = true
			tables = append(tables, &tomlTable{name: strings.Split(m[1], "."), line: 1 + strings.Count(src[:all-len(s)], "\n"), values: map[string]tomlValue{}})
		} else if m := eat(tomlKey); m != nil {
			if len(tables) == 0 {
				return nil, fail("a setting before the first table")
			}
			t := tables[len(tables)-1]
			if _, twice := t.values[m[1]]; twice {
				return nil, fail(m[1] + " is there twice")
			}
			var v tomlValue
			if strings.HasPrefix(s, "[") {
				v.list = true
				s = s[1:]
				for skip(true); !strings.HasPrefix(s, "]"); skip(true) {
					one, ok := str()
					if !ok {
						return nil, fail("a list holds strings in quotes")
					}
					v.s = append(v.s, one)
					if skip(true); strings.HasPrefix(s, ",") {
						s = s[1:]
					} else if !strings.HasPrefix(s, "]") {
						return nil, fail("a comma or ] is missing")
					}
				}
				s = s[1:]
			} else {
				one, ok := str()
				if !ok {
					return nil, fail(m[1] + " needs a string in quotes or a list of them")
				}
				v.s = []string{one}
			}
			t.values[m[1]] = v
		} else {
			return nil, fail("not understood; this file holds tables, strings and lists of strings")
		}
		if skip(false); eat(tomlEnd) == nil {
			return nil, fail("more text than expected")
		}
	}
	return tables, nil
}
