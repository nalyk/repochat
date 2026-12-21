package jobs

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func testAction() *Action {
	return &Action{
		RepoID: "r", SessionID: "s", Checkpoint: "c", Projection: "p", Task: "test", TaskDigest: "t",
		Argv: []string{"go", "test", "./..."}, Env: []string{"HOME=/tmp/home", "LANG=C"}, Network: NetworkNone,
		Limits: []string{"memory=1", "time=10m"}, Policy: "policy", Runner: "run", Toolchain: []string{"/go", "go1.25", "d"},
		Evidence: EvidencePinned, Pinned: "pins", Merge: MergeRequired,
	}
}

func TestActionRoundTrip(t *testing.T) {
	session := testAction()
	session.Evidence, session.Pinned, session.Env, session.Merge = EvidenceSession, "", nil, MergeOptional
	for _, a := range []*Action{testAction(), session} {
		got, err := DecodeAction(a.Encode())
		if err != nil || !reflect.DeepEqual(got, a) {
			t.Errorf("got %+v, %v\nwant %+v", got, err, a)
		}
		if d := got.Differences(a); d != nil {
			t.Errorf("differences %v", d)
		}
	}
}

// Each field, changed or removed alone, gives another record or none.
func TestActionFields(t *testing.T) {
	base := testAction()
	for i := range reflect.TypeOf(*base).NumField() {
		name := reflect.TypeOf(*base).Field(i).Name
		a := testAction()
		f := reflect.ValueOf(a).Elem().Field(i)
		if f.Len() == 0 {
			t.Fatalf("the test action has no %s", name)
		}
		if f.Kind() == reflect.String {
			f.SetString(f.String() + "x")
		} else {
			f.Set(reflect.ValueOf(append(f.Interface().([]string), "x")))
		}
		if bytes.Equal(a.Encode(), base.Encode()) {
			t.Errorf("a changed %s encodes the same", name)
		}
		if d := base.Differences(a); !reflect.DeepEqual(d, []string{name}) {
			t.Errorf("a changed %s is reported as %v", name, d)
		}
		f.SetZero()
		if _, err := DecodeAction(a.Encode()); (err == nil) != (name == "Env") {
			t.Errorf("without %s: %v", name, err)
		}
		if d := base.Differences(a); !reflect.DeepEqual(d, []string{name}) {
			t.Errorf("a missing %s is reported as %v", name, d)
		}
		// The field taken out of the bytes altogether.
		e := encoder{}
		e.text(name)
		if v := reflect.ValueOf(base).Elem().Field(i); v.Kind() == reflect.String {
			e.text(v.String())
		} else {
			e.list(v.Interface().([]string))
		}
		cut := bytes.Replace(base.Encode(), e.b, nil, 1)
		if len(cut) == len(base.Encode()) {
			t.Fatalf("%s is not in the record", name)
		}
		if _, err := DecodeAction(cut); err == nil {
			t.Errorf("a record without the field %s was accepted", name)
		}
	}
}

// Values cannot move between elements or fields unnoticed.
func TestActionBoundaries(t *testing.T) {
	a, b := testAction(), testAction()
	a.Argv, b.Argv = []string{"go", "a b"}, []string{"go", "a", "b"}
	if bytes.Equal(a.Encode(), b.Encode()) {
		t.Error("two argument lists have the same bytes")
	}
	a, b = testAction(), testAction()
	a.RepoID, a.SessionID = "rs", "x"
	b.RepoID, b.SessionID = "r", "sx"
	if bytes.Equal(a.Encode(), b.Encode()) {
		t.Error("two identities have the same bytes")
	}
}

func TestDecodeActionRefuses(t *testing.T) {
	good := testAction().Encode()
	for n := range good {
		if _, err := DecodeAction(good[:n]); err == nil {
			t.Fatalf("accepted the first %d of %d bytes", n, len(good))
		}
	}
	for name, b := range map[string][]byte{
		"trailing": append(bytes.Clone(good), 0),
		"version":  bytes.Replace(good, []byte(actionVersion), []byte("repochat-action-v2"), 1),
		"evidence": bytes.Replace(good, []byte(EvidencePinned), []byte("pinnex"), 1),
	} {
		if _, err := DecodeAction(b); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	a := testAction()
	a.Evidence, a.Pinned = EvidenceSession, ""
	if _, err := DecodeAction(a.Encode()); err == nil || !strings.Contains(err.Error(), "required one") {
		t.Errorf("a required session run: %v", err)
	}
	a = testAction()
	a.Merge = "maybe"
	if _, err := DecodeAction(a.Encode()); err == nil || !strings.Contains(err.Error(), "the merge") {
		t.Errorf("another word for merge: %v", err)
	}
	a = testAction()
	a.Evidence, a.Merge = EvidenceSession, MergeOptional
	if _, err := DecodeAction(a.Encode()); err == nil || !strings.Contains(err.Error(), "pins files") {
		t.Errorf("pinned files in a session run: %v", err)
	}
}

// A record that decodes is the one that its bytes encode: there is no second
// spelling of a record.
func FuzzDecodeAction(f *testing.F) {
	f.Add(testAction().Encode())
	f.Fuzz(func(t *testing.T, b []byte) {
		a, err := DecodeAction(b)
		if err == nil && !bytes.Equal(a.Encode(), b) {
			t.Fatalf("%x decodes to a record with other bytes", b)
		}
	})
}
