package jobs

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

const example = `# The tasks of this repository.
[task.test]
argv    = ["go", "test", "-count=1", "{packages}"]
network = "job-local"
timeout = "5m"
pinned  = [
  "**/*_test.go", # the owner's tests
  'go.mod',
]

[task.test.args.packages]
type    = "go-packages"
default = "./..."

[task.vet]
argv = ["go", "vet", "./..."]
`

func TestParseTasks(t *testing.T) {
	for name, src := range map[string]string{"lf": example, "crlf": strings.ReplaceAll(example, "\n", "\r\n")} {
		got, err := ParseTasks([]byte(src))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want := map[string]*Task{
			"test": {
				Name: "test", Argv: []string{"go", "test", "-count=1", "{packages}"}, Network: NetworkJobLocal,
				Timeout: 5 * time.Minute, Pinned: []string{"**/*_test.go", "go.mod"},
				Args: map[string]Arg{"packages": {Type: "go-packages", Default: []string{"./..."}}},
			},
			"vet": {
				Name: "vet", Argv: []string{"go", "vet", "./..."}, Network: NetworkNone,
				Timeout: 10 * time.Minute, Args: map[string]Arg{},
			},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, want)
		}
	}
}

// Every case is refused for the reason it was written for.
func TestParseTasksRefuses(t *testing.T) {
	const ok = "[task.a]\nargv = [\"go\"]\n"
	for _, c := range []struct{ src, why string }{
		{"x = \"1\"\n", "line 1: a setting before"},
		{"[task.a]\n", "line 1: argv starts"},
		{"[task.a]\nargv = []\n", "argv starts"},
		{"[task.a]\nargv = \"go test\"\n", "argv is a list"},
		{"[task.a]\nargv = [\"/bin/sh\"]\n", "argv starts"},
		{"[task.a]\nargv = [\"{x}\"]\n", "argv starts"},
		{"[task.a]\nargv = [\"go\" \"vet\"]\n", "line 2: a comma"},
		{"[task.a]\nargv = [\"go\", 1]\n", "line 2: a list holds"},
		{"[task.a]\nargv = [\"go\"\n", "a comma"},
		{"[task.a]\nargv = [\"go\\n\"]\n", "a list holds"}, // an escape this file does not have
		{"[task.a]\nargv = [\"g\x00\"]\n", "a list holds"},
		{"[task.a]\nargv = [\"g\xff\"]\n", "UTF-8"},
		{ok + "argv = [\"rm\"]\n", "argv is there twice"},
		{ok + ok, "line 3: [task.a] is there twice"},
		{ok + "shell = \"yes\"\n", "shell is not a setting"},
		{ok + "network = \"host\"\n", "network is"},
		{ok + "network = [\"none\"]\n", "network is one string"},
		{ok + "timeout = \"31m\"\n", "timeout is"},
		{ok + "timeout = \"0s\"\n", "timeout is"},
		{ok + "timeout = \"-5m\"\n", "timeout is"},
		{ok + "timeout = 10\n", "needs a string"},
		{ok + "pinned = \"go.mod\"\n", "pinned is a list"},
		{ok + "pinned = [\"../x\"]\n", "not a pattern"},
		{ok + "pinned = [\"//x\"]\n", "not a pattern"},
		{ok + "pinned = [\"/\"]\n", "not a pattern"},
		{ok + "pinned = [\"a/../../x\"]\n", "not a pattern"},
		{ok + "network = \"none\" timeout = \"1m\"\n", "more text"},
		{"[task.A]\nargv = [\"go\"]\n", "not a name"},
		{"[task]\nargv = [\"go\"]\n", "not a table"},
		{"[[task.a]]\nargv = [\"go\"]\n", "not understood"},
		{"[tool.a]\nargv = [\"go\"]\n", "not a table"},
		{"[task.a.args.x]\ntype = \"go-packages\"\n", "has to come first"},
		{ok + "[task.a.args.x]\ntype = \"go-packages\"\n", "does not use it"},
		{"[task.a]\nargv = [\"go\", \"{x}\"]\n", "does not declare it"},
		{"[task.a]\nargv = [\"go\", \"-run={x}\"]\n", "stands alone"},
		{"[task.a]\nargv = [\"go\", \"{x}\"]\n[task.a.args.x]\ntype = \"any\"\n", "not a type"},
		{"[task.a]\nargv = [\"go\", \"{x}\"]\n[task.a.args.x]\ntype = \"go-packages\"\ndefault = \"-exec=sh\"\n", "default"},
		{"[task.a]\nargv = [\"go\"]\nmodules = \"proxy\"\n", "modules is"},
		{"[task.a]\nargv = [\"make\"]\nmodules = \"cache\"\n", "runs go"},
		{strings.Repeat("#", maxTasksFile+1), "larger"},
	} {
		tasks, err := ParseTasks([]byte(c.src))
		if err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%.80q: got %v, %v; want an error with %q", c.src, tasks, err, c.why)
		}
	}
}

func TestCommand(t *testing.T) {
	tasks, err := ParseTasks([]byte(example))
	if err != nil {
		t.Fatal(err)
	}
	task := tasks["test"]
	for _, c := range []struct {
		args map[string][]string
		want string
	}{
		{nil, "go test -count=1 ./..."},
		{map[string][]string{"packages": {"./internal/repo", "./cmd/..."}}, "go test -count=1 ./internal/repo ./cmd/..."},
	} {
		got, err := task.Command(c.args)
		if err != nil || strings.Join(got, " ") != c.want {
			t.Errorf("%v: got %q, %v", c.args, got, err)
		}
	}
	if task.Argv[3] != "{packages}" {
		t.Error("Command changed the definition")
	}
	for _, args := range []map[string][]string{
		{"other": {"./..."}},
		{"packages": {}},
		{"packages": make([]string, maxValues+1)},
		{"packages": {"./...", "-exec=/bin/sh"}},
	} {
		if got, err := task.Command(args); err == nil {
			t.Errorf("%v gave %q", args, got)
		}
	}
}

func TestGoPackages(t *testing.T) {
	for _, v := range []string{"./...", "./a", "./a/b_c-d.e", "./a/..."} {
		if err := goPackages(v); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
	for _, v := range []string{
		"", ".", "./", "./.git", "./a/.b", "./a..b", "...", "-v", "--", "-exec=sh", "./-v/../..", "..", "./..", "./../x", "./a/../../x", "/etc", "a", "fmt",
		"example.com/x@latest", "./a b", "./a;b", "./a\nb", "./a\n", "./a//b", "./a/", "./a/.", "./a...", "./.../a", "./....",
		"./" + strings.Repeat("a", 400), "./\u202ea",
	} {
		if goPackages(v) == nil {
			t.Errorf("%q was accepted", v)
		}
	}
}

// The digest changes with every field of a definition.
func TestTaskDigest(t *testing.T) {
	base := func() *Task {
		return &Task{Name: "a", Argv: []string{"go", "x"}, Network: NetworkNone, Timeout: time.Minute,
			Pinned: []string{"p"}, Args: map[string]Arg{"x": {Type: "go-packages", Default: []string{"./..."}}}}
	}
	want := base().Digest()
	if base().Digest() != want {
		t.Fatal("the digest is not stable")
	}
	// A field added to either type has to join the digest and this list.
	if n := reflect.TypeOf(Task{}).NumField() + reflect.TypeOf(Arg{}).NumField(); n != 10 {
		t.Errorf("%d fields; update Digest and this test", n)
	}
	for name, change := range map[string]func(*Task){
		"name":    func(t *Task) { t.Name = "b" },
		"argv":    func(t *Task) { t.Argv = []string{"gox"} },
		"network": func(t *Task) { t.Network = NetworkJobLocal },
		"timeout": func(t *Task) { t.Timeout++ },
		"pinned":  func(t *Task) { t.Pinned = nil },
		"merge":   func(t *Task) { t.Required = true },
		"modules": func(t *Task) { t.Modules = true },
		"arg":     func(t *Task) { t.Args["y"] = t.Args["x"]; delete(t.Args, "x") },
		"type":    func(t *Task) { t.Args["x"] = Arg{Type: "other", Default: []string{"./..."}} },
		"default": func(t *Task) { t.Args["x"] = Arg{Type: "go-packages"} },
	} {
		task := base()
		change(task)
		if task.Digest() == want {
			t.Errorf("a changed %s has the same digest", name)
		}
	}
}

// Whatever is accepted can be filled in only with values that pass the
// argument's validator, and starts with a plain tool name.
func FuzzParseTasks(f *testing.F) {
	f.Add(example)
	f.Add("[task.a]\nargv = ['go', \"\\\"\\\\\"] # x\n")
	f.Fuzz(func(t *testing.T, src string) {
		tasks, err := ParseTasks([]byte(src))
		if err != nil {
			return
		}
		for name, task := range tasks {
			if name != task.Name || !nameRe.MatchString(task.Argv[0]) {
				t.Fatalf("accepted %+v", task)
			}
			argv, err := task.Command(nil)
			if err != nil {
				continue
			}
			for _, a := range argv {
				if strings.ContainsAny(a, "{}\x00\n") {
					t.Fatalf("argument %q from %q", a, src)
				}
			}
		}
	})
}

func TestRequiredTask(t *testing.T) {
	const head = "[task.a]\nargv = [\"go\", \"{p}\"]\n"
	const arg = "[task.a.args.p]\ntype = \"go-packages\"\n"
	good := head + "pinned = [\"*_test.go\"]\nmerge = \"required\"\n" + arg + "default = \"./...\"\n"
	tasks, err := ParseTasks([]byte(good))
	if err != nil || !tasks["a"].Required {
		t.Fatalf("%+v, %v", tasks["a"], err)
	}
	optional, err := ParseTasks([]byte(strings.Replace(good, "required", "optional", 1)))
	if err != nil || optional["a"].Required || optional["a"].Digest() == tasks["a"].Digest() {
		t.Errorf("%+v, %v", optional["a"], err)
	}
	for _, bad := range []string{
		strings.Replace(good, "required", "yes", 1),
		strings.Replace(good, "pinned = [\"*_test.go\"]\n", "", 1),
		strings.Replace(good, "default = \"./...\"\n", "", 1),
	} {
		if _, err := ParseTasks([]byte(bad)); err == nil {
			t.Errorf("accepted\n%s", bad)
		}
	}
}
