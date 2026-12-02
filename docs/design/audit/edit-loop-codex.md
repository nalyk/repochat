# Adversarial review of the edit-loop hardening (2026-12-02)

Reviewer: Codex CLI 0.167.0, read-only, reasoning effort high. Scope: `git diff 6dfec89..f4ef618` in internal/repo, internal/tools and internal/cli, guidance code excluded. Prompt: [edit-loop-prompt.txt](edit-loop-prompt.txt). Findings are as received; the disposition follows each one.

## 1. 1: Forged receipts can report a merge that never happened. (high)

- Where: internal/repo/operation.go:171; internal/repo/finish.go:655, readReceipts, findReceipt, checkReceiptSession, FinishCall
- Reproduction: Code-backed, not executed. Let B be main's tip and F a different existing commit. With no session open, write operations.json as [{"id":"forged-finish-01","session":"deadbeef","tool":"finish","digest":"D","state":"done","finished":{"Commit":"F","Head":"F","Base":"B","Before":"B"}}], substituting actual IDs. D is the first 16 lowercase hex characters of SHA-256 over 'finish_session', a NUL byte, and the compact JSON {"expected_checkpoint":"F"}. Call finish_session with that expected_checkpoint and operation_id.
- Effect: FinishCall returns successful replay and the supplied merge result while main remains at B. Receipt contents have no authentication or corroboration; with no session open, even the claimed session is unchecked. Changing a receipt's session field also defeats its cross-session binding.
- Disposition: **Not fixed: outside the threat model.** Forging it needs write access to repochat's state directory (`~/.local/state/repochat`), which no tool gives: writes reach only the session workspace, and operations.json is not in it. A local process that can write there can also rewrite the owner's branch. Recorded so it is not rediscovered as new.

## 2. 1: Reused IDs with different arguments are not consistently refused across tools. (medium)

- Where: internal/repo/operation.go:88; internal/repo/operation.go:193, replayOperation, findReceipt
- Reproduction: Apply a valid change using operation_id="shared-op-0001". Then call abandon_session with the same operation_id. Alternatively, resume through start_session using an ID, then apply a change using that ID.
- Effect: Both calls execute despite having different tools and argument digests. Apply/undo/update consult commit trailers exclusively; start/finish/abandon consult operations.json exclusively. Neither store checks IDs recorded in the other.
- Disposition: **Fixed.** Operation ids are one namespace: apply, undo and update refuse an id a receipt holds; start, finish and abandon refuse an id a checkpoint of the open session carries. Test: TestOperationIDIsRefusedAcrossTools.

## 3. 1: A lost start response can cause the same fresh-start operation to execute twice. (medium)

- Where: internal/repo/session.go:427, StartCall, recordStart
- Reproduction: Call start_session with fresh=true and operation_id="fresh-crash-0001". Terminate the process after the new session.json has been written but before recordStart writes its receipt. Restart and retry exactly the same call.
- Effect: The first new session already exists, but its operation ID exists nowhere durable. The retry removes that workspace and creates another session. There is no started receipt or operation binding in session.json covering this crash window.
- Disposition: **Fixed.** A fresh start writes a "started" receipt before it creates anything and keeps it once the session exists, so a retry after a crash in between is refused, not run over the new session. Test: TestFreshStartRetryAfterACrashIsRefused (covers the refusal; the crash itself is not simulated).

## 4. 1: Receipt eviction permits an acknowledged operation to execute again. (medium)

- Where: internal/repo/operation.go:247, putReceipt
- Reproduction: Call start_session with fresh=true and operation_id="fresh-original-01", producing session B. Make 64 successful start_session calls with fresh=false and distinct IDs, all resuming B. Retry the original fresh=true call with its original ID and arguments.
- Effect: The original receipt has been evicted. Its retry removes B's workspace and starts session C instead of replaying or refusing. The documented 64-receipt implementation limit contradicts the unqualified never-applies-twice guarantee.
- Disposition: **Not fixed: documented limit (corrected in the verification round, below).** Receipts keep the newest 64 "done" entries ("started" ones are never evicted). A retry after 64 newer receipt-bearing calls is not recognised. The guarantee is now stated with this limit in the CLI-parity design (item 2) and the README.

## 5. 1: Successful no-op calls do not reserve their operation IDs. (medium)

- Where: internal/repo/checkpoint.go:324; internal/repo/finish.go:233, UndoToCall, UpdateCall
- Reproduction: At checkpoint H, call undo_to_checkpoint with checkpoint=H and operation_id="undo-noop-0001", omitting optional expected_checkpoint. It succeeds without changing anything. Apply another change, then retry the identical undo call. Also try reusing undo-noop-0001 with a different checkpoint.
- Effect: The retry now performs an undo and creates a checkpoint; changed arguments are also accepted. The original successful no-op wrote neither a trailer nor a receipt. Update's already-contained path has the same omission.
- Disposition: **Fixed for reuse.** An undo or update that had nothing to do records a receipt, so the id cannot be reused for another call; the identical call runs again (it is a no-op or reaches the state it named). Test: TestNoopUndoReservesItsOperationID, which fails without the fix.

## 6. 5: A file containing a displayed masked value can still be moved. (medium)

- Where: internal/repo/changeset.go:1446, refuseLockedWhole, lockedLines
- Reproduction: Commit notes.txt containing UTF-16LE BOM bytes followed by the UTF-16LE encoding of 'token=ghp_' + 36 'A' characters + newline. Start a session and read it: the reader decodes UTF-16 and masks the token. Apply {"changes":[{"op":"move","path":"notes.txt","to_path":"renamed.txt"}]}.
- Effect: The move is accepted. lockedLines returns hideAll for UTF-16, and refuseLockedWhole treats hideAll as permission to proceed. This contradicts the reader's actual masking behavior. Invalid UTF-8 that the reader repairs and masks has the same classification mismatch.
- Disposition: **Fixed.** Removing or moving a whole file is checked against the lines as read_file shows them (UTF-16 decoded, invalid UTF-8 repaired), not only UTF-8 text. Test: TestFilesShownDecodedWithMaskedValuesCannotBeMoved, which failed before the fix.

## 7. 2: A stale expected_checkpoint refusal can change workspace files and session metadata. (medium)

- Where: internal/repo/apply.go:202; internal/repo/session.go:503, ApplyCall, ensure, syncFiles
- Reproduction: In a running session, advance from H1 to H2 and retain a clean tracked notes.txt in the workspace. Add notes.txt to the owner's on-disk .repochatignore. Call apply_changes with expected_checkpoint=H1 and an otherwise valid change to another allowed file.
- Effect: ensure resynchronizes before checkExpected runs: notes.txt is removed from the sparse workspace, the index/sparse configuration changes, and session.json gets a new synced_with value. Only afterward does the call refuse as stale and say nothing changed. Undo/update/finish have the same ensure-before-check ordering.
- Disposition: **Not fixed: not a change made by the call.** What ensure does before the expected_checkpoint check is the owner's withholding rule taking effect, which every call (reads included) applies; the refused call itself writes nothing. Recorded as a precision of "a refusal changes nothing": it means nothing the call asked for.

## 8. 1: An abandonment retry loses the original failure outcome. (low)

- Where: internal/repo/finish.go:1317, AbandonCall
- Reproduction: Create a second linked worktree checking out the session branch using git worktree add --force. Call abandon_session with delete_branch=true and an operation ID. Workspace removal succeeds, branch deletion fails, and the call returns an error. Retry the identical call while the second worktree still holds the branch.
- Effect: The first call nevertheless records a done receipt without its deletion failure. The retry returns success/replayed although the requested branch deletion remains undone. The existing TestAbandonWithBranchDeletionFailureStillLeavesAReceipt explicitly expects this behavior.
- Disposition: **Fixed in the verification round (below).** After an abandon whose workspace was removed but whose branch deletion failed, a retry reports success; the session is closed either way and the branch is listed by `git branch`. Recorded.

## Could not break (as reported)

- Validation limitation: GOCACHE=/tmp/gocache-rv go test ./... failed before compilation: mkdir /tmp/gocache-rv: read-only file system. Findings are code-backed reproductions, not executed fixture results. No files were changed.
- Format: traced masked-input/output checks, combined edit+format validation, CRLF/BOM refusals, and checkpoint rollback. Could not establish a formatter disclosure, repository-program execution, or additional atomicity break. It uses go/format directly.
- Combined operations: traced move+edit, remove+create, and format+move. UTF-8 masked sources encounter the whole-file guard; conflicting whole-file operations and format+move are rejected.
- CLI diff/undo: traced revision validation, --no-ext-diff, --no-textconv, --no-pager, disabled hooks/fsmonitor, filter suppression, and undo's first-parent membership/update-boundary checks. No additional program-execution or foreign-checkpoint bypass established.
- Finish passes the captured immutable commit ID to git merge; squash derives its tree from that captured revision. No additional mismatch between the named revision and merge target established.
- State paths: traced traversal rejection, no-follow session.json reads, fixed receipt-write destinations, and workspace ownership checks. No additional outside-session write/delete established from JSON path fields or ordinary symlink aliases.
- Normal checkpoint retries check stored digests before expected_checkpoint; ordinary receipt replays reject a different currently open session. The forged-state and separate-store exceptions are reported above.

## Weaker suspicions (as reported, not reproduced)

- Concurrent Git configuration changes remain a possible check/use race: checkMergeOptions examines configuration before the merge process reloads it. Installing branch mergeOptions=--squash after the final check may restore owner-checkout modification without landing the revision. Not executed.
- Checkpoint mutations re-read the session head inside checkpoint rather than carrying the head checked against expected_checkpoint. An external Git commit between those reads may allow a mutation against a later generation. Not reproduced; repochat-to-repochat calls are serialized.

## Verification round (Codex, same day)

Codex checked 78e8f09 by reading it (its sandbox could not create a Go build cache, so it ran no test). It accepted findings 1, 3, 6 and 7 as dispositioned, and found the rest incomplete:

- 2: the namespace check read history through a 64 KiB output bound that truncates silently. Now read with the 64 MiB bound findOperation uses, which fails rather than truncates.
- 4: the limit counted "started" receipts, so pending starts shortened the window and could evict the receipt just written. Now the newest 64 "done" receipts are kept, "started" ones do not count, and the receipt just written is never evicted. Test: TestTheNewestDoneReceiptIsKept; TestStartedReceiptsAreNeverEvicted updated to 65.
- 5: an identical retry of a no-op undo or update ran again and could act on later changes. It is now replayed as the no-op it was. A no-op whose receipt cannot be written fails, which changes nothing. TestNoopUndoReservesItsOperationID covers an intervening change.
- 8: an abandon whose branch deletion failed now records the failure in its receipt, and a retry reports it again. TestAbandonWithBranchDeletionFailureStillLeavesAReceipt updated accordingly.
- 7: the README now says that a refused call still applies the owner's current withholding rules, like every call.

## Second verification round (Codex, same day)

Codex accepted every item after 02c668e: 2, 5, 8 and the new issues fixed; 4 and 7 accepted as dispositioned. It found one more low issue: a replayed no-op reported the session's current checkpoint, not the one the no-op found. The receipt now records that checkpoint and the replay describes it (TestNoopUndoReservesItsOperationID checks the returned checkpoint; it fails without the fix).
