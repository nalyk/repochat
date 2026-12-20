package repo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Call is what a mutating call says about itself, beyond its arguments.
type Call struct {
	// Op is the operation id the caller chose for this call; "" for none.
	Op string
	// Digest is the digest of the call's arguments, recorded with Op.
	Digest string
	// Expect is the checkpoint the session must be at, as a hexadecimal
	// prefix of 7 to 64 characters of its ID; "" for no check.
	Expect string
	// Session is the session the call is meant for, as SessionInfo.SessionID
	// names it; "" for whichever is open.
	Session string
	// Check, when set, may refuse a finish of this session at this full
	// commit ID. A retry that is answered from its receipt does not ask it.
	// It must call no method of Sessions.
	Check func(session, head string) error
}

var (
	// OperationIDRe is the form of an operation id.
	OperationIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{8,64}$`)
	// ExpectRe is the form of an expected checkpoint.
	ExpectRe = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)
	// DigestRe is the form of an argument digest: the first 16 hexadecimal
	// characters of a SHA-256.
	DigestRe = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// validateCall refuses a Call whose fields are not in their forms. It reads
// no session state, so it runs before the lock is taken.
func validateCall(call Call) error {
	if call.Expect != "" && !ExpectRe.MatchString(call.Expect) {
		return fmt.Errorf("the expected checkpoint %q is not a checkpoint ID: give 7 to 64 hexadecimal characters of the ID that session_status shows (nothing was changed)", SanitizeLine(truncate(call.Expect, 40)))
	}
	if call.Session != "" && !sessionKeyRe.MatchString(call.Session) && !sessionIDRe.MatchString(call.Session) {
		return fmt.Errorf("the session_id %q is not a session id: copy the one that start_session or session_status shows (nothing was changed)", SanitizeLine(truncate(call.Session, 40)))
	}
	if call.Op != "" {
		if !OperationIDRe.MatchString(call.Op) {
			return fmt.Errorf("the operation_id %q is not an operation id: give 8 to 64 letters, digits, dots, underscores or hyphens (nothing was changed)", SanitizeLine(truncate(call.Op, 40)))
		}
		if !DigestRe.MatchString(call.Digest) {
			return errors.New("an operation id needs a digest of the call's arguments: 16 lower-case hexadecimal characters (nothing was changed)")
		}
	}
	return nil
}

// checkSession refuses a call that names another session than the open one.
// It does not say which one is open: a conversation that is behind has to look
// at the session before it acts on it.
func checkSession(rec *sessionRecord, want string) error {
	if want == "" || want == rec.name() {
		return nil
	}
	return errors.New("another session is open, not the one session_id names; another conversation may have started it. Call session_status and look at it before you act on it (nothing was changed)")
}

// checkExpected refuses a call made for a session that is no longer at the
// checkpoint it names: head is the session branch's head (the full ID),
// expect the hexadecimal prefix the caller gave, or "" for none.
func checkExpected(head, expect string) error {
	if reason := movedReason(head, expect); reason != "" {
		return &ChangeError{Reason: reason}
	}
	return nil
}

// checkExpectedPlain is checkExpected for the calls that are not change sets
// (undo, update, finish): the refusal is plain text, without a change set's
// "the whole change set was refused".
func checkExpectedPlain(head, expect string) error {
	if reason := movedReason(head, expect); reason != "" {
		return errors.New(reason + " (nothing was changed)")
	}
	return nil
}

// movedReason is why a session at head is not at the checkpoint expect
// names, or "" when it is (or no checkpoint was named).
func movedReason(head, expect string) string {
	if expect == "" || strings.HasPrefix(head, strings.ToLower(expect)) {
		return ""
	}
	return fmt.Sprintf("the session moved: it is at checkpoint %s, not %s; another conversation may be editing it. Call session_status, read the files again and retry with the new checkpoint", head[:12], SanitizeLine(expect))
}

// replayOperation answers a call whose operation id the session has already
// recorded: the same arguments give the earlier result (Replayed, nothing is
// written), other arguments are refused. It returns nil, nil when the call
// has no operation id or the id is new. chain is the session's checkpoints,
// newest first, and the lock is held.
func (s *Sessions) replayOperation(ctx context.Context, rec *sessionRecord, chain []string, call Call, tool string) (*Applied, error) {
	if call.Op == "" {
		return nil, nil
	}
	cp, digest, found, err := s.findOperation(ctx, rec, chain, call.Op)
	if err != nil {
		return nil, err
	}
	if !found {
		rs, err := s.readReceipts()
		if err != nil {
			return nil, fmt.Errorf("%w (nothing was changed)", err)
		}
		i := slices.IndexFunc(rs, func(r receipt) bool { return r.ID == call.Op })
		if i >= 0 && rs[i].Tool == tool && rs[i].Digest == call.Digest && rs[i].Session == rec.ID {
			// An undo or update that had nothing to do: the retry reports that,
			// and does not act on whatever happened since.
			pol, err := s.policy(ctx, rec)
			if err != nil {
				return nil, err
			}
			at := slices.Index(chain, rs[i].Checkpoint)
			if at < 0 {
				return nil, refusal("", "operation_id %s was used by a call whose checkpoint is no longer on the session; choose a new id (nothing was changed)", call.Op)
			}
			parent := ""
			if at+1 < len(chain) {
				parent = chain[at+1]
			}
			cp, err := s.reader().describeCheckpoint(ctx, pol, chain[at], parent)
			if err != nil {
				return nil, err
			}
			return &Applied{Checkpoint: *cp, Replayed: true, Fresh: "[this call was already made and had nothing to do; nothing was done again]\n"}, nil
		}
		if i >= 0 {
			return nil, refusal("", "operation_id %s was already used for a different call; choose a new id (nothing was changed)", call.Op)
		}
		return nil, nil
	}
	if digest != call.Digest {
		return nil, refusal("", "operation_id %s was already used for a different call; choose a new id (nothing was changed)", call.Op)
	}
	return &Applied{Checkpoint: *cp, Replayed: true}, nil
}

// findOperation looks for the checkpoint of the session that carries
// operation id op: it reads the messages of the whole chain (newest first,
// the base last) with one git log. Operation ids of an earlier session are
// not on this chain and are not found.
func (s *Sessions) findOperation(ctx context.Context, rec *sessionRecord, chain []string, op string) (cp *Checkpoint, digest string, found bool, err error) {
	if len(chain) < 2 {
		return nil, "", false, nil
	}
	ws := s.reader()
	out, err := ws.git(ctx, 64<<20, "log", "--first-parent", "--no-color", "--format=%H%x1f%B%x1e", chain[0], "^"+chain[len(chain)-1])
	if err != nil {
		return nil, "", false, err
	}
	for _, entry := range strings.Split(string(out), "\x1e") {
		id, msg, ok := strings.Cut(strings.TrimLeft(entry, "\n"), "\x1f")
		if !ok {
			continue
		}
		if _, _, o, d := checkpointKind(msg); o != op {
			continue
		} else {
			digest = d
		}
		i := slices.Index(chain, id)
		if i < 0 || i+1 >= len(chain) {
			return nil, "", false, errors.New("git log named a commit that is not on the session's chain")
		}
		pol, err := s.policy(ctx, rec)
		if err != nil {
			return nil, "", false, err
		}
		cp, err := ws.describeCheckpoint(ctx, pol, id, chain[i+1])
		if err != nil {
			return nil, "", false, err
		}
		return cp, digest, true, nil
	}
	return nil, "", false, nil
}

const (
	operationsFile = "operations.json"
	maxReceipts    = 64
	receiptStarted = "started"
	receiptDone    = "done"
)

// receipt is what start_session, finish_session and abandon_session leave
// behind for a retry to find: these calls leave no checkpoint to carry a
// trailer. A finish writes "started" right before it merges into the owner's
// branch and "done" once the session is closed; start and abandon write
// "done" only. Session is the session the call acted on: a receipt answers a
// retry only while no other session is open (see checkReceiptSession).
type receipt struct {
	ID       string       `json:"id"`
	Session  string       `json:"session,omitempty"`
	Tool     string       `json:"tool"`
	Digest   string       `json:"digest"`
	State    string       `json:"state"`
	Time     time.Time    `json:"time"`
	Finished *Finished    `json:"finished,omitempty"`
	Info     *SessionInfo `json:"info,omitempty"`
	// Error is the failure a call that otherwise took effect reported; a
	// retry reports it again.
	Error string `json:"error,omitempty"`
	// Checkpoint is the checkpoint an undo or update that had nothing to do
	// found the session at; its retry reports that one.
	Checkpoint string `json:"checkpoint,omitempty"`
}

// readReceipts returns the receipts, oldest first. A missing file gives none,
// and so does a zero-byte one, which is what a crash before the first write
// can leave. A file that cannot be read, or that holds anything else that
// does not parse, is an error naming it, so that a call with an operation id
// is never run on a guess.
func (s *Sessions) readReceipts() ([]receipt, error) {
	data, err := os.ReadFile(filepath.Join(s.dir, operationsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the operation receipts cannot be read, so the retry check cannot be made: %v", pathErrCause(err))
	}
	if len(data) == 0 {
		return nil, nil
	}
	var rs []receipt
	if err := json.Unmarshal(data, &rs); err != nil {
		return nil, fmt.Errorf("%s in repochat's state directory is damaged (%v), so the retry check cannot be made; the owner can inspect or delete it", operationsFile, err)
	}
	return rs, nil
}

// findReceipt looks up the receipt for call, for the tool named. It returns
// nil, nil when the call has no operation id or the id is new; the lock is
// held. The same id with another digest or tool is refused, and so is an id
// whose finish began merging without reporting.
func (s *Sessions) findReceipt(ctx context.Context, tool string, call Call) (*receipt, error) {
	if call.Op == "" {
		return nil, nil
	}
	if used, err := s.opOnOpenSession(ctx, call.Op); err != nil {
		return nil, fmt.Errorf("%w (nothing was changed)", err)
	} else if used {
		return nil, fmt.Errorf("operation_id %s was already used for a different call; choose a new id (nothing was changed)", call.Op)
	}
	rs, err := s.readReceipts()
	if err != nil {
		return nil, fmt.Errorf("%w (nothing was changed)", err)
	}
	for i := range rs {
		r := &rs[i]
		if r.ID != call.Op {
			continue
		}
		if r.Digest != call.Digest || r.Tool != tool {
			return nil, fmt.Errorf("operation_id %s was already used for a different call; choose a new id (nothing was changed)", call.Op)
		}
		if r.State != receiptDone {
			what := "began merging"
			if tool == "start" {
				what = "began starting a session"
			}
			return nil, fmt.Errorf("the %s_session call with this operation_id %s and did not report its outcome; the owner can check with `repochat session` and `git log` (nothing was run)", tool, what)
		}
		return r, nil
	}
	return nil, nil
}

// reserveNoop records the operation id of an undo or update that had nothing
// to do, so that the id cannot be used again for another call. A receipt
// that cannot be written fails the call, which changed nothing.
func (s *Sessions) reserveNoop(call Call, session, tool, checkpoint string) error {
	if err := s.putReceiptFull(receipt{ID: call.Op, Session: session, Tool: tool, Digest: call.Digest, State: receiptDone, Checkpoint: checkpoint}); err != nil {
		return fmt.Errorf("%w (nothing was changed)", err)
	}
	return nil
}

// opOnOpenSession reports whether a checkpoint of the open session carries
// operation id op. It reads the branch through the owner's repository, so it
// works before the workspace is opened; the lock is held.
func (s *Sessions) opOnOpenSession(ctx context.Context, op string) (bool, error) {
	rec, err := s.readRecord()
	if err != nil || rec == nil {
		return false, nil // no session, or one start or abandon may replace
	}
	ref := "refs/heads/" + rec.Branch
	head, code, err := s.owner.gitText(ctx, "rev-parse", "--verify", "-q", ref+"^{commit}")
	if err != nil {
		return false, err
	}
	if code != 0 || !objectIDRe.MatchString(head) {
		return false, nil // the branch is gone: nothing carries the id
	}
	// The same 64 MiB bound as findOperation; git's output beyond it is an
	// error, never a silently shorter history.
	out, err := s.owner.git(ctx, 64<<20, "log", "--first-parent", "--no-color", "--format=%B%x1e", head, "^"+rec.Base, "--")
	if err != nil {
		return false, err
	}
	for _, msg := range strings.Split(string(out), "\x1e") {
		if _, _, o, _ := checkpointKind(strings.TrimLeft(msg, "\n")); o == op {
			return true, nil
		}
	}
	return false, nil
}

// checkReceiptSession refuses to answer call from r while a session other
// than r's is open: an id used again in a later session names work that
// session has not had done. open is the ID of the session open now, "" for
// none. A start is answered only while its own session is open (needOpen);
// a finish or an abandon also when none is, which is what a retry after
// its session closed finds. A receipt without a session, written before
// receipts named theirs, matches no open session.
func checkReceiptSession(r *receipt, call Call, open string, needOpen bool) error {
	if open == "" && !needOpen {
		return nil
	}
	if r.Session != "" && r.Session == open {
		return nil
	}
	return fmt.Errorf("operation_id %s belongs to an earlier session; choose a new id (nothing was changed)", call.Op)
}

// openSessionID is the ID of the session session.json records, "" for none.
// The lock is held.
func (s *Sessions) openSessionID() (string, error) {
	rec, err := s.readRecord()
	if err != nil || rec == nil {
		return "", err
	}
	return rec.ID, nil
}

// putReceipt records the receipt of call, made in the session named,
// replacing an earlier receipt of the same id and keeping the newest
// maxReceipts. The lock is held.
func (s *Sessions) putReceipt(call Call, session, tool, state string, fin *Finished, info *SessionInfo) error {
	return s.putReceiptErr(call, session, tool, state, fin, info, "")
}

// putReceiptErr is putReceipt with the failure the call reported.
func (s *Sessions) putReceiptErr(call Call, session, tool, state string, fin *Finished, info *SessionInfo, failure string) error {
	return s.putReceiptFull(receipt{ID: call.Op, Session: session, Tool: tool, Digest: call.Digest, State: state, Finished: fin, Info: info, Error: failure})
}

// putReceiptFull records nr, replacing an earlier receipt of the same id.
func (s *Sessions) putReceiptFull(nr receipt) error {
	call := Call{Op: nr.ID}
	if call.Op == "" {
		return nil
	}
	rs, err := s.readReceipts()
	if err != nil {
		return err
	}
	rs = slices.DeleteFunc(rs, func(r receipt) bool { return r.ID == call.Op })
	nr.Time = time.Now().UTC()
	rs = append(rs, nr)
	// The newest maxReceipts "done" receipts are kept, the one just written
	// always among them. A "started" receipt is never evicted and does not
	// count: it is what refuses a retry of a call that may have taken effect.
	done := func() int {
		return len(slices.DeleteFunc(slices.Clone(rs), func(r receipt) bool { return r.State != receiptDone }))
	}
	for done() > maxReceipts {
		i := slices.IndexFunc(rs, func(r receipt) bool { return r.State == receiptDone && r.ID != call.Op })
		if i < 0 {
			break
		}
		rs = slices.Delete(rs, i, i+1)
	}
	data, err := json.Marshal(rs)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(s.dir, operationsFile, append(data, '\n')); err != nil {
		return fmt.Errorf("the operation receipt cannot be written: %v", pathErrCause(err))
	}
	return nil
}

// dropReceipt removes the receipt of call. The lock is held. A receipt that
// cannot be rewritten stays, which refuses the retry: the safe side.
func (s *Sessions) dropReceipt(call Call) {
	if call.Op == "" {
		return
	}
	rs, err := s.readReceipts()
	if err != nil {
		return
	}
	rs = slices.DeleteFunc(rs, func(r receipt) bool { return r.ID == call.Op })
	if data, err := json.Marshal(rs); err == nil {
		writeFileAtomic(s.dir, operationsFile, append(data, '\n'))
	}
}
