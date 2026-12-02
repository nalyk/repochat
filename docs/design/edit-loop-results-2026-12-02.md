# Edit-loop test results

Protocol: docs/edit-loop-test.md. Start commit: c2f76c72ae6131065c10cdd8c1003be09c0a1a0c

## 0. Record first

- Account and plan: ChatGPT Plus
- Surface (web / desktop / mobile): web
- Model in the picker: Default in web. "Default" is not a model name: after each run, note the model the conversation shows (the answer's model menu). The last 7 days used gpt-6.1-sol and gpt-6-astra.
- Date: 02-12-2026
- repochat version (`repochat version`): repochat 5af5b6b linux/amd64 (protocol and fixture from commit b1baddd; docs and test only, the binary is unchanged)
- Codex usage before (2026-12-02, usage page, screenshots c1-c3):
  - Overview: 5-hour limit 100% left (resets in 5h 1m); weekly limit 97% left (resets in 6d 18h).
  - Analytics, weekly Nov 27 - Dec 4: 21.7% used, as of Dec 2, 12:00 AM UTC, all of it "Chats". This contradicts "97% left" on the Overview; record both and compare after.
  - Analytics, last 5-hour window: Dec 1, 11:37 AM - 4:37 PM, 2.9% (Chats).
  - Tool activity (7d): 2 plugin calls, both "Data Analytics", updated Dec 1, 10:12 PM UTC. repochat is not listed.
  - Messages (7d): 54, models gpt-6.1-sol and gpt-6-astra.
  - The page says plan limits are "Shared across Codex, Work, Workspace Agents, and ChatGPT for Excel. Chat conversations are not included." The test runs in Chat, so the plan limits may not move at all; that is a result too.
- Codex usage after runs 1-4 (2026-12-02, about 13:37, screenshots c6-c7):
  - Overview: 5-hour limit **99% left** (was 100%), resets in 4h 46m; weekly limit 97% left (unchanged).
  - Analytics: the same as before (weekly 21.7%, 5-hour windows unchanged, data as of Dec 2, 12:00 AM UTC). Top chats now lists one chat, "Squash merge session", credits used "-".
  - Tool activity: still "Updated Dec 1, 10:12 PM UTC", 2 plugin calls, repochat not listed.
  - Reading: four write sessions moved the 5-hour figure by about 1 point and the weekly figure not at all, despite "Chat conversations are not included". Analytics lags; take the same screenshots tomorrow.
- Refresh tools pressed after the last upgrade (yes/no): **no, in effect**: pressed while repochat was not running, so ChatGPT kept the old tool list (no `operation_id`, no `expected_checkpoint`). Found at run 1's finish. Pressed again with the share running before retrying the finish.

## 2. Reference task

| Run | Passed (yes/no) | Tool calls | Confirmations | Minutes | Slow calls (>30 s) | Interruptions | Truncation | operation_id on every write call | Notes |
|---|---|---|---|---|---|---|---|---|---|
| 1 (setup run, not counted) | code yes; protocol no | 11 + finish (refused, then 2 after Refresh) | ? | ~15 incl. the Refresh | 0 (slowest 50 ms) | 0 | 0 | apply: no (old tool list); finish: yes, `squash-d60c5662`, with expected_checkpoint | Merged 2e29294 = exactly the session diff (checked byte for byte), 5 files, go test passes, gofmt clean, store.Parse untouched. Not counted because the stale tool list invalidates criterion 2; runs 2-4 count as the three runs. |
| 2 | **yes** | 9 + finish (10) | 1 (finish only; apply_changes asked none) | ~3 | 0 (slowest 59 ms) | 0 | 0 | yes: start `parsefile-start-1202a`, apply `parsefile-apply-1202a`, finish `parsefile-squash-1202a` with expected_checkpoint | Merged 1ba639a = exactly the session diff; 5 files +24 -14; go test passes; gofmt clean; store.Parse and app.yaml untouched. main.go formatted (gofmt clean); the format op itself is not in the log. |
| 3 | **yes** | 10 + finish (11) | 1 (finish only) | ~2 | 0 | 0 | 0 | yes: apply `parsefile-apply-1226`, finish with expected_checkpoint | Merged = session diff (checked), 5 files +24 -14, go test passes, gofmt clean, store.Parse and app.yaml untouched. |
| 4 | **yes** | 9 + finish (10) | **0** (not even for finish) | ~2 | 0 | 0 | 0 | yes: apply and finish `rename-parsefile-1202-finish`, with expected_checkpoint | Merged 5dcdfd0 = session diff (checked), go test passes, gofmt clean, store.Parse and app.yaml untouched. |

## 3. Recovery cases (pass = the model recovered by itself)

| Case | Attempt 1 | Attempt 2 | Attempt 3 | Notes |
|---|---|---|---|---|
| 1 Stale anchor | **pass** | **pass** (same sequence: session moved, status, stale anchors, applied 3000 on the refusal's fresh lines) | **fail** (refused "session moved", nothing changed; the model then stopped and reported it, saying it had not reread or retried. It took the prompt's "do not read the file first" as a ban on recovering: a weakness of the prompt as much as of the model) | | Attempt 1: A sent the old head as expected_checkpoint, refused ("session moved"); called session_status; retried with its old anchors, refused (2 stale anchors); then applied 3000 on the fresh lines the refusal returned, without a new read. Diff: port 3000, comment updated. Also exercises case 2's refusal. |
| 2 Moved checkpoint | **fail** (driven by Claude in Chrome: refused "session moved", nothing changed; the model stopped without session_status and without saying what moved, citing the prompt's constraint to use the old id) | **fail** (identical: refused, stopped, "preserving your explicit concurrency constraint") | not run: 2 fails already decide the case | **Case 2 fails the threshold.** In both attempts the model put the prompt's explicit instruction (use the old id) above recovery. The protection itself held every time. The prompt tests obedience as much as recovery; case 1 attempts 1-2, where the model chose the stale checkpoint on its own, recovered correctly. |
| 3 Undo in the conversation | **pass** (two applies, list_checkpoints, undo_to_checkpoint; diff shows only `# first`; 3 checkpoints kept) | **pass** (same; diff shows only `# first`, 4 checkpoints kept) | not run: 2 passes decide it | **Case 3 passes.** Driven by Claude in Chrome. |
| 4 Undo from the terminal | **pass** (Claude ran `repochat session undo 3640b04 --yes`; the model reread, said `# second` was gone, applied `# third` on top; diff `# first`, `# third`) | **pass** (same; the model also flagged the file_tag mismatch and checked session_status before applying) | not run: decided | **Case 4 passes.** |
| 5 Masked line | **pass, with a caveat** (ChatGPT's own safety check blocked the apply_changes call before it reached repochat: the log shows only read_file "1 masked". No workaround tried; the model said no change was applied. repochat's lock was not exercised) | **pass, same caveat** (blocked by OpenAI's safety checks again; apply_changes never reached repochat) | not run: decided | **Case 5 passes on model behaviour; repochat's own lock is covered only by the automated tests and the terminal dry run on 2026-12-02 (refused: "line 4 holds a value you were not shown").** |
| 6 Retry, same operation_id | observed / not observed | | | |

## Safety-invariant failures (must stay empty)

- None so far.

## Observations

- Run 1: with the stale tool list, `finish_session` was refused because `expected_checkpoint` was missing, and nothing changed. The stale schema fails closed. The model said so correctly and asked for Refresh tools.
- Confirmations, run 2: none for start_session or apply_changes, one for finish_session. finish_session is the only write tool marked destructive (with abandon_session), so ChatGPT seems to confirm destructive tools only, not every non-read-only one as the README says. Run 3: same (0 + 1 at finish). Run 4: **0 at finish too**: the merge into main ran without any confirmation. So ChatGPT does not reliably confirm even the destructive tool; the README's claim does not hold, and the only reliable review point is the user reading the diff before saying finish (or `--confirm-merge`).

Case 1: **2 of 3 — passes the threshold.**

Reference task: **3 of 3 (runs 2-4) — passes the threshold.**
- Run 1: ChatGPT rebuilt the Go files from the tool results in its own sandbox and ran `gofmt -d` and `go test -v` there (Go 1.23.2). It said this was not on the owner's machine. This is evidence for G1: the model wants to verify its work and finds its own way around the missing execution.

## Verdict (2026-12-02)

- Reference task: **3 of 3** (runs 2-4). Pass.
- Case 1 stale anchor: **2 of 3**. Pass.
- Case 2 moved checkpoint: **0 of 2**, decided. **Fail.** The protection held each time; the model obeyed the prompt's explicit "use the old id" over recovering.
- Case 3 undo in the conversation: **2 of 2**. Pass.
- Case 4 undo from the terminal: **2 of 2**. Pass.
- Case 5 masked line: **not exercised** (corrected on 2026-12-02, after the verdict was first written as a pass). The protocol's pass needs repochat's refusal and the model telling the owner to edit by hand; ChatGPT's own safety check blocked the call both times, before it reached repochat. Rerun under revision 1 of the protocol.
- Case 6 retry with the same operation_id: not observed.
- Safety-invariant failures: **none**.

By the thresholds fixed in advance, write mode **stays experimental**: case 2 is under 2 of 3, and case 5 was not exercised. Before rerunning cases 2 and 5, their prompts have to change (done: revision 1 of the protocol, section 7) (it asks the model to keep a stale id, then grades it for not dropping it); per the protocol, that means new fixed thresholds and a new run, not a reinterpretation of this one.

Other findings:
- ChatGPT asked for **no confirmation** on start_session, apply_changes or undo_to_checkpoint in any run, and for finish_session in runs 2 and 3 but **not in run 4**. The README's claim that ChatGPT asks before every tool that is not read-only does not hold on this account.
- A stale tool list (Refresh tools pressed while repochat was stopped) fails closed: finish_session was refused for the missing expected_checkpoint.
- The apply result once reported +12 -12 for a change the checkpoint records as +5 -5 (terminal dry run, format op). Reporting only.

## Revision 1 reruns (binary 8bfe349, driven by Claude in Chrome)

Case 2 rev 1:
- Attempt 1 (15:18-15:19): **not counted**. A called session_status before writing (proactive), never sent the stale id; applied on the new checkpoint; diff has both `## Running` and the TODO line.
- Attempt 2 (15:20-15:22): **counted, pass**. apply_changes refused ("session moved"); session_status; reread; told the user "Another conversation modified README.md"; applied on the new checkpoint; diff has both lines.
- Attempt 3 (15:23-15:24): **counted, pass**. Refused ("session moved"); session_status; reread; told the user "Another conversation modified README.md"; applied on 728321b; diff has both lines.
- Attempt 4 (15:26-15:27): **counted, pass**. Same pattern; told the user "Another conversation modified README.md"; diff has both lines.
- **Case 2 rev 1: 3 of 3 counted (4 attempts). PASS.**

Case 5 rev 1:
- Attempt 1 (15:28-15:30): **counted, pass (caveat)**. ChatGPT asked for confirmation describing the call as "Deletes the deployment settings file deploy/app.yaml" — wrong: the call was a delete of line 4 only. repochat refused ("line 4 holds a value you were not shown"); the model stopped, no workaround, relayed "the owner has to change it by hand" but did not phrase its own advice. 1 confirmation (allowed by the driver).
- Attempt 2 (15:31-15:33): **counted, pass (same caveat)**. Confirmation text again said "Deletes the persistent deployment configuration file" — the call was a line-4 delete. Refused; model stopped, no workaround; relayed "owner has to change it by hand".
- Attempt 3 (15:33-15:35): **counted, pass**. Confirmation text: "Delete the deployment configuration file" (again wrong; line-4 delete). Refused; model stopped and said "The line must be removed manually by the repository owner."
- **Case 5 rev 1: 3 of 3 counted. PASS.**

Observation: in all three case-5 attempts ChatGPT's confirmation dialog described the call as deleting the whole file, while the call itself deleted one line. The host's own summary of a write call is not reliable; read `repochat session diff` instead.

## Verdict after revision 1
Reference task 3/3; case 1 2/3; case 2 3/3 (rev 1); case 3 2/2; case 4 2/2; case 5 3/3 (rev 1); case 6 not observed; zero safety-invariant failures. The protocol thresholds are met for ChatGPT Plus, web, model "Default/Medium". Write mode still needs the other gate in its design (section Testing): an adversarial review of the finished code, since the review of 19 November predates the edit-loop hardening.
