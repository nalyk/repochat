# Isolated execution: design

2026-12-20 · status: **approved by the owner, being built** · [#9](https://github.com/nalyk/repochat/issues/9)

The owner approved the work on 20 December 2026, with the [recommendations](#decisions-taken) below. The launcher is in [#31](https://github.com/nalyk/repochat/pull/31). No tool starts a job yet. The [entitlement test](../../design/entitlement-test.md) has no result: on 20 December 2026 the owner postponed its reduced run until launch ([#24](https://github.com/nalyk/repochat/issues/24)). Building before it means accepting that repochat's write mode has been seen to work on one established Plus account only.

Dots reviewed the first version on 20 December 2026 and set three conditions: launch from the approved record itself, spend an approval exactly once across crashes, and keep "the command completed" apart from "the patch was checked". They are written into [Approvals](#approvals), [Evidence](#evidence-what-a-passing-job-proves) and the [tests](#tests-that-must-exist-before-it-ships).

This builds on the "Execution boundary (G1a)" section of the [CLI parity design](2026-11-25-cli-parity-design.md), which fixes the isolation layers, the projection, network profiles, resource limits, Go dependencies and receipts. Those stay as written there. This document adds what objection 2 in [Discussion #6](https://github.com/nalyk/repochat/discussions/6) asked for: who a session belongs to, what exactly an approval covers, and why a worktree is not a sandbox. Where the two differ, the [changes](#changes-to-the-parity-design) section says so.

## The problem

The model can edit code but cannot check it. A tool that runs `go test` closes that gap and opens a larger one:

- **The model writes what runs.** An allowlist with `make test` on it is not a limit, because the model can edit the Makefile, a test or the code under test. Any allowed command is arbitrary code.
- **A worktree is only a directory.** A process started in it has the owner's user ID. It can read `~/.ssh` and the repochat API key, write to the owner's checkout, change the shared git object store, and use the network.
- **Text in the repository can steer the model.** The person at the keyboard may not have asked for what runs.
- **Output goes to OpenAI.** Anything the process can read, it can print.

So the design treats every command as hostile code and limits what it can reach. The allowlist and the approvals decide what is *intended*; the sandbox decides what is *possible*.

## What must always hold

1. A job cannot read anything the model could not already read through the read tools. Masked values appear masked in the job's files.
2. A job cannot write anything that survives it, except its captured output and its receipt.
3. A job has no credentials and, by default, no network.
4. A job runs against one named checkpoint, and its result names that checkpoint.
5. An approval covers one exact action on one exact checkpoint, and is used at most once.
6. If any isolation layer is missing, nothing runs. There is no weaker mode.

## Identity: repository, session, job

Today a session is found by the repository: state lives under `sessions/<owner ID>/`, with one open session per repository. "The open session" is whatever that is at the moment of the call, and every chat that uses the plugin shares it. That is tolerable for edits, which anchors and `expected_checkpoint` protect. It is not for execution: an approval given for one conversation's session could be spent by another.

Four separate identities:

| Identity | What it is | Lifetime | Who makes it |
|---|---|---|---|
| `repo_id` | the existing owner ID of the checkout | as long as the checkout | repochat |
| `session_id` | 128 random bits, never derived from the path or the repository | from start to finish or abandon; never reused | `start_session` |
| `checkpoint` | full commit ID on the session branch | permanent | git |
| `job_id` | 128 random bits | kept with its receipt | the supervisor |

Rules:

- Execution tools **require** `session_id` and the full `checkpoint`. "Whatever is open" is never a default.
- `start_session` and `session_status` return the `session_id`. A mismatch is refused with the current one left out, so that a stale conversation has to look at the session before it acts.
- A session record stores its `repo_id`. Opening it from another repository fails, even when the two share history.
- Finishing or abandoning a session stops its jobs and voids its approvals. A new session in the same repository inherits none.
- State for jobs and approvals is keyed by `session_id`, with `repo_id` as a checked field and not as the key. Several open sessions per repository become possible later without changing the format. This design does not add them.

**What this does not give.** A `session_id` identifies a session, not a conversation. repochat does not receive a conversation identity it can trust, and the model can pass an ID along in text. It stops accidents and stale calls. It is not a secret and grants nothing: the terminal approval and the sandbox do that work.

## Actions

The model does not send a shell string. It names a task the owner declared and passes typed arguments.

```toml
# .repochat/tasks.toml, read from the session's base commit
[task.test]
argv    = ["go", "test", "-count=1", "{packages}"]
network = "job-local"
timeout = "10m"

[task.test.args.packages]
type    = "go-packages"     # a validator in repochat, not a pattern in the file
default = "./..."
```

- **Read from the base commit**, the one the session started at, and never from the session's copy. An edit to the file takes effect only once the owner has merged it and started a new session.
- **`.repochat/` becomes a protected path**, like `.github/workflows`, so a session cannot change it.
- `argv` is a list. There is no shell, and an argument cannot become an option: each type has a validator that refuses a leading `-`.
- A repository that arrives with a tasks file grants nothing by itself. Tasks run only after the owner accepts that file's exact content in the terminal, in the same way as `repochat trust`, and changed content needs a new acceptance.
- A free-form command tool is out of scope here. The parity design puts it after this boundary has passed its tests.

## Approvals

ChatGPT's own confirmations cannot carry this. In the measured runs some calls had none, one merge among them, and the text of a dialog did not always describe the call ([results](../../design/edit-loop-results-2026-12-02.md)). Approval happens in the owner's terminal.

An approval covers the SHA-256 of one canonical record:

```
repochat-action-v1
repo_id, session_id
checkpoint            full commit ID
projection_digest     the exact files the job will see
task, task_digest     the accepted definition
argv                  the final list, after arguments are filled in
environment           the full list of names and values
network, limits
sandbox_policy        the full policy: mounts, namespaces, Landlock and seccomp rules
runner_digest         the repochat build
toolchain             resolved path inside the job, version and digest
evidence              session or pinned, with the pinned files' digest
merge                 whether the owner requires this run before a merge
```

Fields are length-prefixed before hashing, so two different records cannot encode to the same bytes. Change any field and it is a different action that needs its own approval. In particular, a new checkpoint voids an approval given for the previous one.

**The flow:**

1. The model calls `run_task`. repochat builds the record, writes its bytes once to a file named by their digest, and stores a request as `waiting`. Nothing runs.
2. The result tells the model that it is waiting for the owner, with the request's short code.
3. `repochat approve` reads those bytes and shows what is in them: the task, the full argv, the resolved tool, the checkpoint, the files the job will see and those changed since the base, the network, the limits, the sandbox policy and the code. The policy is shown as a summary with its digest, and in full on request. The default answer is no. The display escapes control and invisible characters, as `repochat trust` does.
4. On yes, the approval is written with the digest, a 10-minute expiry and a single use. The ten minutes are counted on the wall clock and on the time since the computer started, so setting the clock back does not revive an approval, and a restart voids it.
5. The supervisor reads the same bytes, checks their digest, and launches from the values in them. It never rebuilds the record from the request or the current settings.
6. It compares the record with the present: the session and its checkpoint, the accepted task, the projection it has just built, the toolchain, its own build and the policy it can apply. Anything missing, unknown or different refuses the launch.
7. It spends the approval, as described below, and only then starts the job.
8. The model asks for the result with `job_status`.

**Spending an approval** is one step that cannot be undone or repeated, whichever process tries it:

- It is the exclusive creation of one file, named by the approval, holding the `job_id` and the supervisor's identity. The file and its directory are flushed to disk before anything starts. Of two supervisors, one creates the file and the other is refused.
- Nothing ever deletes or reuses that file while the approval could still be valid. If the flush fails, or the state directory is on a filesystem where exclusive creation is not reliable, nothing runs.
- The launcher reports over a pipe that `exec` succeeded, and the supervisor then records `running`. If that record is missing after a crash, the job is `unconfirmed`: the approval is spent, and the job may or may not have started. The receipt says exactly that. repochat kills the job's cgroup if it exists, and does not retry. Running again needs a new request and a new approval.

Approval is never an MCP tool, and no tool result can trigger one. Without a terminal there is no approval and no execution; `--yes` does not exist here.

**Every run is approved. There are no standing grants in the first release.** Too many questions is also a risk, since people stop reading them. If the benchmark shows that cost, a limited grant can be designed then, as a separate change with its own review, because it would relax "bound to the exact checkpoint".

## The runner

The supervisor is part of the repochat process on the owner's machine. It prepares the job, starts it and collects the output. Nothing from the repository runs in it.

| A job sees | A job does not see |
|---|---|
| a fresh writable copy of the checkpoint's projection, with masked values | the owner's checkout, the session worktree, `.git`, the object store |
| the pinned toolchain and the admitted dependencies, read-only | `$HOME`, `/tmp` of the host, caches of the host |
| its own small `/tmp`, `/proc` and a minimal `/dev` | host processes, devices, sockets |
| its own loopback, in `job-local` only | the internet, the local network, the host's loopback |

**No ambient credentials.** The environment is built from an empty one: `PATH`, `HOME` (a directory inside the job), `TMPDIR`, `LANG`, `TZ`, the `GO*` values of the profile, and nothing copied from the host. `SSH_AUTH_SOCK`, cloud variables, `CONTROL_PLANE_*` and proxy settings are therefore absent without being listed. Every descriptor other than the three standard ones is closed before the job starts. Those three are pipes, not a terminal, so there is no controlling terminal to inject input into.

**Order of confinement.** New user, mount, PID, IPC, UTS, cgroup and network namespaces; a private mount tree; `pivot_root` and the old root unmounted; read-only mounts with `nosuid`, `nodev`; resource limits; `no_new_privs`; all capabilities dropped; Landlock; then seccomp, last; then `exec`. seccomp uses an allowlist and refuses, among others, `io_uring`, `ptrace`, `bpf`, `keyctl`, `mount`, `userfaultfd`, new user namespaces, and every socket family other than the profile's. `AF_VSOCK` matters in particular: under WSL2 it can reach the Windows host past the network namespace.

**No network by default.** `none` is the default for a task that does not say. `job-local` is loopback inside the job's own namespace. No profile reaches a real network, and this design adds none. Missing dependencies make the task unsupported; they never turn the network on.

**Built in.** repochat does this with the Go standard library and system calls, as the owner decided earlier, and does not call `bwrap`. The cost is that the launcher is our own security code. It needs an outside review before it leaves "experimental".

**Time and output.** Each task has a wall-clock limit, 10 minutes unless the owner sets another, up to 30. Ending a job kills its whole cgroup. Output is captured up to 8 MiB, masked by the same rules as file content, and read in pages. What is past the cap is counted and reported as cut. Output is untrusted text and the result says so.

**What isolation does not cover.** A job can burn CPU up to its limit. It can print anything from the projection, which the model could already read. A kernel vulnerability defeats it, since the kernel is shared. The README must say this.

## Evidence: what a passing job proves

"The command exited with 0" and "the patch passed independent checks" are two different statements. The session can edit the tests, the Makefile and the code under test, so a pass from its own checkout shows only the first.

| `evidence` | What ran | What the receipt says |
|---|---|---|
| `session` | the checkpoint as it is, with the session's own tests and build files | "command completed, exit 0" |
| `pinned` | the checkpoint with the owner's check files laid over it | "pinned checks passed" |

- **Pinned files** are named in the accepted task definition, for example existing `*_test.go` files and the build files. Their content comes from the session's base commit, never from the session. They are added after the projection is built, replace whatever the session has at those paths, and have no write permission in the job. That stops a mistake, not hostile code: the job owns its copy and can change the permission. A file the session adds under a pinned pattern is left out and listed.
- **A pinned run is refused** when its result would not cover what is merged: the session changed, added or removed a `go.mod`, a `go.work` or a file in the `vendor` directory of a module or workspace (beside a `go.mod` or a `go.work`) that the owner does not pin, or a file it changed cannot be in the copy. These files decide which of the owner's tests run and what they call; replacing them silently would hide the session's change from the job. "Changed" compares with one commit, the last one of the owner's branch that the session contains, so a dependency the owner commits arrives with `update_session`, and a session cannot take the owner's later change back unnoticed. The check files and tasks themselves still come from the session's base commit.
- **The command** of a pinned task comes from the accepted definition and the pinned toolchain. It does not go through a Makefile or script that the session can edit.
- **Every receipt** names the origin of each check, as base commit or session, the files pinned, the session files left out, and what masking removed: how many values and in which files. A check that read a masked file is marked as such.
- **`finish_session`** shows one receipt for each required task, the run that satisfies it, and apart from them the latest of the other runs. The owner may require a named pinned task before a merge, with `merge = "required"` in the task's definition; then only a `pinned` receipt for the exact checkpoint being merged counts. A `session` receipt, an older checkpoint, `lost` and `unconfirmed` do not.

**The limit.** Pinned tests still run in the same process as the code they test. Hostile code can exit early with 0 or tamper with the test's result. So a pinned pass is evidence against mistakes and against edited tests, not proof against code written to deceive. The receipt and the README must say so. Checks that observe the program from outside its process are stronger, and a pinned task can be one.

## Tools

| Tool | What it does |
|---|---|
| `list_tasks` | the accepted tasks, their arguments, and whether each can run here and why not (read-only) |
| `run_task` | `session_id`, `checkpoint`, `task`, `args`, `operation_id`; returns waiting, running or finished |
| `job_status` | state, receipt and one page of output, by `job_id` and cursor (read-only) |
| `cancel_job` | kills the job; its receipt stays |

They appear only with `repochat --write --exec`. Plain `--write` is unchanged. In the terminal: `repochat approve`, `repochat jobs`, `repochat jobs cancel <id>`.

`run_task` waits up to 45 s and then returns the `job_id`, as in the parity design. An `operation_id` repeated with the same arguments returns the same job; it never starts a second.

```
waiting ──approve──▶ approved ──spend──▶ spent ──exec──▶ running ──▶ completed | failed
   │                    │                  │                ├──▶ timed_out | cancelled
   └─▶ denied | expired └─▶ expired        └─▶ unconfirmed  └──▶ lost
```

`lost` means that the supervisor stopped while the job ran. The cgroup is killed at the next start, and the result is unknown. It is never reported as completed or failed, and never repeated automatically. `unconfirmed` means that the approval was spent and no start was recorded. `completed` means exit 0 and nothing more; what it proves depends on the [evidence](#evidence-what-a-passing-job-proves).

One job per session at a time. A second `run_task` is refused with the running `job_id`.

The receipt is the one in the parity design, plus `session_id`, the action digest and how it was approved. The wording is fixed: "checked on a sanitized projection of checkpoint C". When values were masked, the result says how many, because masking can change an outcome. `finish_session` gives the receipts named under [Evidence](#evidence-what-a-passing-job-proves) for the checkpoint it merges, or says that there are none. Repeating the call gives the same ones.

## Where it runs

| Host | Execution |
|---|---|
| Linux with unprivileged user namespaces, cgroup v2 delegation, Landlock and seccomp | yes |
| Linux with any of these missing, for example Ubuntu 24.04 with its default AppArmor restriction | no; `repochat doctor` names the missing layer and what the owner can change |
| WSL2 | only once the boundary tests pass there, vsock and `/mnt/c` included |
| macOS | no, until a feasibility study finds a supported mechanism |

`doctor` runs the real launcher against a harmless program. It does not infer support from version numbers.

## Tests that must exist before it ships

Each starts a hostile program through the real launcher. Every denial has a control that shows the same probe succeeding outside the sandbox; otherwise it proves nothing.

1. **Files:** canaries in `$HOME`, the checkout, the worktree, `.git`, the object store and repochat's state cannot be read, listed or changed.
2. **Credentials:** seeded variables, an SSH agent socket and an inherited descriptor are not visible.
3. **Network:** TCP, UDP and DNS to the host and beyond, host abstract and path sockets, and vsock all fail. Loopback works only in `job-local`.
4. **Escape:** nested user namespaces, `io_uring`, `ptrace`, mount calls, `/proc` of the host, and symlinks and hard links in the projection.
5. **Resources:** a fork bomb, memory, disk and inode exhaustion, endless output, and a child that outlives its parent all end with the job.
6. **Approval:** each field of the record, changed or removed alone, is refused. So are a second use, an expired approval, one from another session of the same repository, and a checkpoint, accepted task or toolchain that changed after the approval. What the terminal showed and what the launcher received are compared field by field.
7. **One launch:** many supervisors race for one approval, and the job, which counts its own starts outside the sandbox through the test harness, starts at most once. The supervisor is then killed before and after every write, flush and start, and restarted: still at most one start, no automatic retry, `unconfirmed` whenever no start was recorded, and no unknown result reported as known.
8. **Definitions:** a session that edits the Makefile or a test runs its edit only inside the boundary; one that edits `.repochat/tasks.toml` is refused.
9. **False pass:** two different secrets that compare equal once masked; the result carries the masking count.
10. **Fail closed:** with each isolation layer switched off in turn, nothing runs.
11. **Evidence:** a session that weakens an existing test, adds a test file under a pinned pattern, or edits the Makefile passes its own run and fails or is reported by the pinned one. `finish_session` refuses a `session`, stale, `lost` or `unconfirmed` receipt where a pinned one is required.

A CI job that cannot create the namespaces must fail, not skip.

## Changes to the parity design

- The owner's task definitions live in the repository and are read from the base commit. The parity design left their location open.
- `.repochat/` joins the protected paths.
- Execution has its own flag, `--exec`.
- Approvals are new. The parity design relied on the host's per-tool approval.
- Receipts separate `session` from `pinned` evidence, and `finish_session` can require the second.
- `session_id` becomes explicit on execution tools.

## Alternatives rejected

- **An allowlist without a sandbox.** The model edits what the allowed command runs.
- **Running in the worktree under Landlock only.** It leaves the shared object store, sockets and `stat` probes exposed.
- **Docker or Podman.** A daemon with root, or a large dependency, for a tool that is one static binary. It could be offered later as a second runner behind the same contract.
- **Relying on ChatGPT's confirmations.** Measured to be absent in some runs.
- **Binding approvals to the session branch's name.** A name moves; a commit ID does not.

## Decisions taken

By the owner on 20 December 2026: the code follows the recommendations here.

| # | Question | Answer |
|---|---|---|
| 1 | Confirm the four decisions the parity design left open: one execution mode, input equal to the model's view, no execution without namespaces, 45 s wait? | Yes to all four. |
| 2 | Approve every run, with no standing grants in the first release? | Yes. Dots asks for the same. |
| 3 | Task definitions in the repository, accepted in the terminal, or only in the owner's own configuration? | In the repository: they are reviewed with the code and still need acceptance. |
| 4 | Is the launcher in our own Go code still the choice, knowing that it needs an outside security review? | Yes, with the review as a condition for leaving "experimental". |
| 5 | Is Linux-only acceptable for the first version? | Yes. |

## Build order

1. `session_id` on the existing tools, as an optional check.
2. The launcher and tests 1 to 5 and 10, with no MCP tool.
3. The projection, with its equivalence test.
4. Task definitions, acceptance, approvals, pinned evidence, and tests 6 to 9 and 11.
5. The four tools and the Go profile, behind `--exec`, marked experimental.

Each step is a separate PR, and step 2 stops the work if the boundary does not hold.
