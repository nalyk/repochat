package jobs

import (
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"
)

// Action is everything an approval covers. The owner is shown its encoded
// bytes, decoded, and a job is launched from the same bytes: there is no
// second source for any value in it.
type Action struct {
	RepoID, SessionID string
	Checkpoint        string // full commit ID
	Projection        string // digest of the files the job sees
	Task, TaskDigest  string
	Argv              []string // final, arguments filled in
	Env               []string // the whole environment
	Network           string
	Limits            []string // name=value
	Policy            string   // the sandbox policy in full
	Runner            string   // digest of this build of repochat
	Toolchain         []string // for each read-only directory: path here, path in the job, version, digest
	Evidence          string   // EvidenceSession or EvidencePinned
	Pinned            string   // digest of the pinned files, "" for EvidenceSession
	Merge             string   // MergeRequired or MergeOptional
}

// What a run is evidence of.
const (
	EvidenceSession = "session" // the session's own tests and build files
	EvidencePinned  = "pinned"  // the owner's, laid over them
)

// What a run is to a merge. It is in the record because a finish that is
// repeated has no session to read the tasks from.
const (
	MergeRequired = "required" // the pinned run that the owner's tasks file asks for
	MergeOptional = "optional" // any other
)

const actionVersion = "repochat-action-v1"

// encoder writes every value with its length, so that two different records
// are never the same bytes.
type encoder struct{ b []byte }

func (e *encoder) size(n int) { e.b = binary.BigEndian.AppendUint64(e.b, uint64(n)) }

func (e *encoder) text(s string) {
	e.size(len(s))
	e.b = append(e.b, s...)
}

func (e *encoder) list(l []string) {
	e.size(len(l))
	for _, s := range l {
		e.text(s)
	}
}

type decoder struct {
	b   []byte
	bad bool
}

func (d *decoder) size() int {
	if len(d.b) < 8 {
		d.bad, d.b = true, nil
		return 0
	}
	n := binary.BigEndian.Uint64(d.b)
	d.b = d.b[8:]
	if n > uint64(len(d.b)) { // an element takes a byte at least, or its length
		d.bad, d.b = true, nil
		return 0
	}
	return int(n)
}

func (d *decoder) text() string {
	n := d.size()
	s := string(d.b[:n])
	d.b = d.b[n:]
	return s
}

func (d *decoder) list() (l []string) {
	for n := d.size(); n > 0 && !d.bad; n-- {
		l = append(l, d.text())
	}
	return l
}

// Encode returns the bytes that are stored, shown, hashed and launched from.
// Each field is written with its name.
func (a *Action) Encode() []byte {
	e := encoder{}
	e.text(actionVersion)
	v := reflect.ValueOf(a).Elem()
	for i := range v.NumField() {
		e.text(v.Type().Field(i).Name)
		if v.Field(i).Kind() == reflect.String {
			e.text(v.Field(i).String())
		} else {
			e.list(v.Field(i).Interface().([]string))
		}
	}
	return e.b
}

// DecodeAction is the reverse of Encode. It refuses a record of another
// version, with an unknown or missing field, or with anything after the last.
func DecodeAction(b []byte) (*Action, error) {
	d := decoder{b: b}
	if d.text() != actionVersion {
		return nil, errors.New("this is not an action record of this version")
	}
	a := &Action{}
	v := reflect.ValueOf(a).Elem()
	for i := range v.NumField() {
		if name := v.Type().Field(i).Name; d.text() != name {
			return nil, fmt.Errorf("the action record has no %s where it belongs", name)
		}
		if v.Field(i).Kind() == reflect.String {
			v.Field(i).SetString(d.text())
		} else {
			v.Field(i).Set(reflect.ValueOf(d.list()))
		}
	}
	if d.bad || len(d.b) > 0 {
		return nil, errors.New("the action record is damaged")
	}
	if err := a.complete(); err != nil {
		return nil, err
	}
	return a, nil
}

// complete makes sure that no field is missing. An empty environment and a
// session run's empty Pinned are values.
func (a *Action) complete() error {
	v := reflect.ValueOf(a).Elem()
	for i := range v.NumField() {
		switch name := v.Type().Field(i).Name; {
		case v.Field(i).Len() > 0 || name == "Env":
		case name == "Pinned" && a.Evidence == EvidenceSession:
		default:
			return fmt.Errorf("the action record has no %s", name)
		}
	}
	if a.Evidence != EvidenceSession && a.Evidence != EvidencePinned {
		return fmt.Errorf("the action record has the evidence %q", a.Evidence)
	}
	if a.Merge != MergeRequired && a.Merge != MergeOptional {
		return fmt.Errorf("the action record has the merge %q", a.Merge)
	}
	if a.Merge == MergeRequired && a.Evidence != EvidencePinned {
		return errors.New("the action record has a session run as a required one")
	}
	if a.Evidence == EvidenceSession && a.Pinned != "" {
		return errors.New("the action record pins files for a session run")
	}
	return nil
}

// PolicyDigest names the isolation policy of a record.
func PolicyDigest(a *Action) string { return digest([]byte(a.Policy)) }

// Differences names the fields in which the two differ.
func (a *Action) Differences(b *Action) (names []string) {
	x, y := reflect.ValueOf(a).Elem(), reflect.ValueOf(b).Elem()
	for i := range x.NumField() {
		same := x.Field(i).Len() == y.Field(i).Len()
		if same && x.Field(i).Len() > 0 {
			same = reflect.DeepEqual(x.Field(i).Interface(), y.Field(i).Interface())
		}
		if !same {
			names = append(names, x.Type().Field(i).Name)
		}
	}
	return names
}
