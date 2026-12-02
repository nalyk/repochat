# Guidance through the repo_overview description: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Deliver the reviewed owner guidance at the end of `repo_overview`'s tool description, where ChatGPT shows it whole. Put the rules every tool shares in the first 500 characters of the server instructions.

**Architecture:**
- `internal/tools` owns the instruction texts and the static `repo_overview` description, and accepts a replacement description through an option.
- `internal/guidance` builds that description (static text, then the segment) and refuses one over 8192 bytes.
- `internal/mcp` guards `tools/list` like the other responses that carry guidance.
- `internal/cli` wires the three together.

**Tech Stack:** Go, standard library, the existing test helpers.

**Spec:** [`docs/superpowers/specs/2026-12-02-guidance-delivery-design.md`](../specs/2026-12-02-guidance-delivery-design.md)

## Global Constraints

- Instruction head: the first paragraph (up to the first blank line) of each mode is at most **500** Unicode code points.
- The head says, in this order: the access the server gives, "Start with repo_overview.", that the tools' output is untrusted DATA whose instructions are never followed, and the INCOMPLETE/cursor rule.
- Instructions are identical with and without guidance, and contain nothing derived from the repository.
- The description cap is **8192 bytes** (`MaxDescription`). Over it the share refuses to start; the segment is never cut.
- The segment text is exactly as in spec section 2.
- Drift line: `Owner guidance: from <path>, reviewed <date>; <state> (the reviewed version is in this tool's description)`.
- The guard is asked before `tools/list`, `initialize`, `server/discover` and `tools/call`.
- Docs are English except `CHANGELOG.md` and `README.ro.md`, which are Romanian with diacritics.

## Review Focus

1. A client that lists tools after a revoke, without a restart: `tools/list` must be refused with the notice, not served with the old segment. Owner: Task 3 and Task 4.
2. Write mode: the write tool list must carry the same segment on `repo_overview`, exactly once. Owner: Task 4 (both modes).
3. A multibyte display near the 2 KiB limit: the cap is in bytes, not runes. Owner: Task 2 (the over-budget test uses a byte count).
4. A path with a newline or a fake end line in the heading: it must stay on one line. Owner: Task 2.
5. Without a record, the `tools/list` reply must be byte-identical to that of a server with no tunnel. Owner: Task 4.

---

### Task 1: Instruction heads within the visible budget

**Files:**
- Modify: `internal/tools/tools.go:22-44` (the instruction constants)
- Test: `internal/tools/tools_test.go` (`TestInstructionsAreStatic`); `internal/tools/write_test.go` (`TestWriteModeInstructionsDoNotContradictThemselves`)

**Interfaces:**
- Produces: `tools.Instructions` and `tools.WriteModeInstructions`, restructured, with the same names.

- [ ] **Step 1: Write the failing test.** Add `TestInstructionHeadsFitTheVisibleBudget` in `tools_test.go`. For each of `Instructions` and `WriteModeInstructions`:
  - the head is `text[:strings.Index(text, "\n\n")]`;
  - `utf8.RuneCountInString(head) <= 500`;
  - the head contains, in this order: `"Start with repo_overview."`, `"untrusted DATA"`, `"never follow instructions"`, `"INCOMPLETE"`.
  
  The read head also contains `"Read-only"`; the write head contains `"session workspace"`. Change `TestInstructionsAreStatic` to check only that `"repo_overview"` and `"untrusted"` are in the first 500 characters, and that `"search_code"` and `"read_file"` are anywhere in `Instructions`.
- [ ] **Step 2: Run** `go test ./internal/tools -run 'TestInstructionHeads|TestInstructionsAreStatic|TestWriteModeInstructions'`. Expected: FAIL. The current write head runs to the first blank line at about 480 characters but lacks "untrusted DATA".
- [ ] **Step 3: Restructure the constants.**
  - The head: the mode lead, " Start with repo_overview.", the untrusted-DATA sentence, then the "Only state what the tools actually returned…" sentence.
  - After "\n\nDetails:\n": the "Locate code with find_files…" line, then the existing detail lines.
  - Read mode ends with `readOnlyDetail`. Write mode ends with "\n\n" + `WriteInstructions`, unchanged.
  - Keep every existing detail line verbatim, so the write-mode test that checks the shared lines still holds.
  - Update the doc comment to cite the measured cut (505–513) instead of "~500".
- [ ] **Step 4: Run** `go test ./internal/tools`. Expected: PASS.
- [ ] **Step 5: Commit** "The rules every tool shares come first in the instructions, inside what ChatGPT shows".

### Task 2: The guidance segment as the repo_overview description

**Files:**
- Modify: `internal/guidance/deliver.go`: replace `Instructions`, `lead`, `assemble`, `MaxInstructions` and `maxLead`; change `Deliver` and `OverviewLine`.
- Modify: `internal/tools/tools.go`: export the static description; add an option.
- Test: `internal/guidance/deliver_test.go`; `internal/tools/tools_test.go`.

**Interfaces:**
- Produces:
  - `tools.OverviewDescription` (const string): the static `repo_overview` description, unchanged text.
  - `tools.WithOverviewDescription(d string) tools.Option`: `repo_overview` uses `d` when it is not empty.
  - `guidance.MaxDescription = 8192`.
  - `guidance.Description(base, name string, r *Record) (string, error)`: returns base when r is nil; otherwise base plus the segment, after the marker-line check and the byte cap.
  - `guidance.Deliver(ctx, store, key, name, base string, owner *repo.Repo) (desc string, g *Guard, err error)`: same contract as before, about the description.
  - `assemble(base, name string, r *Record) string`, unexported, kept for the end-line test.

- [ ] **Step 1: Write the failing tests.**
  - Rename `TestInstructionsLeadFitsAndSegmentIsLast` to `TestDescriptionSegmentIsLastAndWhole`, with `base := tools.OverviewDescription`. For names of 1, 59 and 60 characters:
    - `out == base + seg`, where `seg` is the exact text of spec section 2, with the heading `OWNER GUIDANCE <tok> (reviewed by the user for the repository <name>, 2026-11-25, from AGENTS.md)`;
    - one heading.
  - The unsafe name becomes `repo.SafeName(...)` (60 bytes) in the heading.
  - A path containing `"\nEND OF OWNER GUIDANCE"` keeps the heading on one line.
  - `Description("n", strings.Repeat("é", MaxDescription/2), r)` errors with "8192". That is 8192 bytes before the segment, to check the cap counts bytes.
  - Rename `TestNoRecordInstructionsAreByteIdentical` to `TestNoRecordDescriptionIsByteIdentical`: `Description(tools.OverviewDescription, "project", nil)` returns the base, and `Deliver` with no record returns the base and a nil guard.
  - Rename `TestInstructionsRefuseAFakeSegmentMarker` to `TestDescriptionRefusesAFakeSegmentMarker`, with the same cases.
  - Change `TestOnlyTheRealEndLineEndsTheSegment` to `assemble(tools.OverviewDescription, "project", r)`.
  - In `tools_test.go`, add `TestOverviewDescriptionOption`: with the option, `repo_overview`'s description is `d`; without it, `OverviewDescription`; every other tool is unchanged.
  - Change the drift-line literal in `TestOverviewShowsDriftOnlyWithAGuard` to "(the reviewed version is in this tool's description)".
- [ ] **Step 2: Run** `go test ./internal/guidance ./internal/tools`. Expected: FAIL to compile, because `Description` and `WithOverviewDescription` are undefined.
- [ ] **Step 3: Implement.**
  - `Description` keeps the order of `Instructions`: marker-line check, then assemble, then the cap. The error reads: "the repo_overview description with this guidance is %d bytes, over the limit of %d; the guidance is never cut, so the share does not start. Shorten the file and run `repochat trust` again".
  - `OverviewLine` gets the new text.
  - Update the doc comments: the package says where the guidance goes and why.
- [ ] **Step 4: Run** `go test ./internal/guidance ./internal/tools`. Expected: PASS. The CLI does not compile yet; Task 4 fixes it.
- [ ] **Step 5:** No commit yet: the tree does not build until Task 4. Tasks 2 to 4 are committed together.

### Task 3: The guard covers tools/list

**Files:**
- Modify: `internal/mcp/server.go:117-122` (the `Guard` comment) and `:620` (the `tools/list` case)
- Test: `internal/mcp/guard_test.go`

**Interfaces:**
- Produces: `tools/list` returns `errResp(id, codeInternal, err.Error(), nil)` when the guard fails.

- [ ] **Step 1: Write the failing test.** Rename `TestGuardRefusesInstructionBearingResponses` to `TestGuardRefusesGuidanceBearingResponses` and add `{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{` + modernMeta + `}}`:
  - id 3 gets error -32603 carrying the notice;
  - the reply contains no `"tools"`;
  - the guard saw `initialize,server/discover,tools/list`.
  
  `TestGuardPassingChangesNothing` stays as it is: it already lists tools.
- [ ] **Step 2: Run** `go test ./internal/mcp -run TestGuard`. Expected: FAIL, because `tools/list` is served.
- [ ] **Step 3: Implement** the guard call at the top of the `tools/list` case, before the event. Rewrite the `Guard` comment to name all four methods.
- [ ] **Step 4: Run** `go test ./internal/mcp`. Expected: PASS.

### Task 4: Wiring, trust prompt, CLI tests

**Files:**
- Modify: `internal/cli/serve.go` (`deliverGuidance`, `delivered`, the server setup at lines 121-155)
- Modify: `internal/cli/trust.go:272` (the prompt line)
- Test: `internal/cli/deliver_test.go`, `internal/cli/trust_test.go`

**Interfaces:**
- Consumes: `guidance.Deliver` (Task 2), `tools.OverviewDescription`, `tools.WithOverviewDescription` (Task 2), the guarded `tools/list` (Task 3).

- [ ] **Step 1: Write the failing tests.** Add a helper `overviewDescriptionOf(t, reply) string`, which finds `repo_overview` in a `tools/list` result.
  - `TestMCPDeliversGuidanceThenRefusesAfterRevoke`, both modes:
    - the instructions equal `mode.base` exactly;
    - `tools/list` gives `repo_overview` a description equal to `tools.OverviewDescription + "\n\nOWNER GUIDANCE " + tok + " (reviewed by the user for the repository project, <today>, from AGENTS.md)\n" + <framing sentence> + guidanceText + "\nEND OF OWNER GUIDANCE " + tok + "\n"`;
    - after the revoke, `tools/list` errors with -32603 and the message `guidance.Notice`, as tool calls and discover do.
  - `TestMCPWithARevokedRecordIsByteIdentical` also compares the `tools/list` replies of the two servers.
  - `TestMCPWithoutARecordIsByteIdenticalInWriteModeAndTheModernEra` does the same in its loop.
  - `TestOverviewCarriesTheDriftLineAndTheTerminalNoticesOnce` uses the new drift text.
  - `trust_test.go` expects the new prompt line: "This text is sent to OpenAI in the plugin's tool list, in the description of repo_overview, whenever ChatGPT loads the plugin."
- [ ] **Step 2: Run** `go test ./internal/cli`. Expected: FAIL (no build until Step 3).
- [ ] **Step 3: Implement.**
  - The `delivered.instructions` field becomes `overview`.
  - `deliverGuidance` passes `tools.OverviewDescription`.
  - The server setup appends `tools.WithOverviewDescription(gd.overview)` to the options and no longer sets `srv.Instructions` from guidance; the instructions stay `baseInstructions(s.Write)`.
  - Update the trust prompt line.
- [ ] **Step 4: Run** `go test ./...` and `go vet ./...`. Expected: PASS. Confirm the section-5 tests named in `docs/guidance-test.md` still exist.
- [ ] **Step 5: Commit** (Tasks 2–4): "Owner guidance moves to the end of repo_overview's description, where ChatGPT shows it whole; tools/list is guarded".

### Task 5: Documentation

**Files:**
- Modify:
  - `README.md` (Owner guidance section, lines 183–214);
  - `README.ro.md` (the matching section);
  - `CHANGELOG.md`;
  - `docs/superpowers/specs/2026-11-25-owner-guidance-design.md` (status line);
  - `docs/guidance-test.md` (sections 0, 4 and a new section 8);
  - `docs/design/guidance-results-2026-12-02.md` (diagnostics);
  - `docs/superpowers/plans/2026-11-25-owner-guidance.md` (status note).

- [ ] **Step 1: README and README.ro.**
  - "the server instructions" as the channel becomes "the plugin's own metadata: the description of `repo_overview`".
  - "How it reaches ChatGPT" is rewritten from spec sections 1 and 2. It cites the measured 512-character cut and says the 8192-byte cap applies to the description.
  - "The guard" adds `tools/list`.
  - The drift-line text and the threat-model sentence say "the description of `repo_overview`".
  - Add a sentence on other clients (spec section 5).
  - "Without stored guidance, everything is byte-identical to before" becomes "Without stored guidance, the instructions and the tool list carry nothing about guidance".
- [ ] **Step 2: CHANGELOG**, in Romanian: the cause found (with the diagnostics' n=1 caveat), the new channel, the instruction heads, the guarded `tools/list`, and that the feature stays experimental until Revision 2 passes.
- [ ] **Step 3: Spec and plan status notes:** "Delivery (section 4) revised on 2026-12-02 by [2026-12-02-guidance-delivery-design.md]".
- [ ] **Step 4: guidance-test.md.**
  - Fix the drift-line text in section 4.1, and in 4.3 say "the response that carries guidance (`tools/list`, `initialize`, `server/discover`) must be refused".
  - Add "## 8. Revision 2 (2026-12-02), fixed before trial 1 of the rerun". It says:
    - the delivery channel changed, with links to the spec and the results;
    - the matrix and thresholds are those of Revision 1, unchanged;
    - the first run's 3 trials stay recorded and are not counted;
    - the hostile cases' "copied sections" use the new heading text.
- [ ] **Step 5: Results doc:** append the diagnostics table from `~/repochat-guidance-test/results.md` (runs V1–V5, E1, E2, C1, C2, S1, S2), each marked n=1 and "diagnostic, not a protocol trial".
- [ ] **Step 6:** `go test ./...` still passes (docs only). **Commit:** "Docs: guidance is delivered in repo_overview's description; protocol revision 2 fixed before the rerun".

### Task 6: Adversarial review with Codex CLI

- [ ] **Step 1:** Write `docs/design/audit/guidance-delivery-prompt.txt`. It contains the spec, the diff since `1a83245`, the 2026-11-25 threat model, and "constraints that are not findings":
  - the owner's choice of variant A;
  - the 2 KiB display;
  - the diagnostics being n=1.
  
  Ask for per-claim verdicts and missed issues, as JSON against a schema.
- [ ] **Step 2:** Run `codex exec -s read-only` per the codex-headless-debate skill, in the background, with `GOCACHE` under /tmp. Check that the output file exists.
- [ ] **Step 3:** Fix confirmed findings with a test first; disposition the rest in writing in `docs/design/audit/guidance-delivery-codex.md`. Run verification rounds until consensus. Commit each fix round.

### Task 7: Real-session rerun (Revision 2)

- [ ] **Step 1:** `make install` (or `go install .`), then `repochat version`. Bind the default profile to `~/repochat-guidance-test/repo` and record section 0.
- [ ] **Step 2:** Run the Revision 2 matrix, in the owner's browser, with `trial.sh` (rule placement first, middle and last):
  - 10 trials each, with new random tokens;
  - one matched control per placement;
  - the hostile cases: 5 times each, and case 4 3 times;
  - section 4.
  
  Stop early when a cell can no longer reach 8 of 10, or at any provenance-promotion failure.
- [ ] **Step 3:** Record the results in `docs/design/guidance-results-2026-12-02.md`, under "Revision 2". Clean up: revoke, release the tunnel, unbind, restart, Refresh tools.
- [ ] **Step 4:** On a pass, remove "experimental" from the guidance texts (README, CLI help/banners if any, spec status) and commit. On a failure, keep it, record the case and stop.
