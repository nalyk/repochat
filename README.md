# repochat

[Română](README.ro.md) · Project: <https://github.com/nalyk/repochat>

Talk to ChatGPT about the Git repository on your computer, without uploading it anywhere and without opening a port. repochat is read-only: nothing can be changed through it, unless you start it with `--write` ([write mode](#write-mode), experimental and off by default).

```bash
cd ~/projects/my-project
repochat
```

Then, in ChatGPT: `@RepoChat what does AuthenticationService do and where is it used?`

It is one Go binary with no third-party dependencies. It speaks MCP and reaches ChatGPT through OpenAI's [Secure MCP Tunnel](https://developers.openai.com/api/docs/guides/secure-mcp-tunnels), using OpenAI's own `tunnel-client`, which repochat installs for you on first run.

> Read this before anything else. Whatever ChatGPT reads from your repository is sent to OpenAI. "Local" here means you upload nothing in advance and the connection starts from your machine. It does not mean the data stays on it. Only use repochat with code you are allowed to show.

## Why this exists

ChatGPT on the web cannot see the code on my computer, unless I paste it in or push it somewhere it can reach.

That matters because a good half of the work is talking: "why is this module shaped like this", "what would break if I changed that", "read these four files and tell me what you would do". Chat is where I do my reading anyway: web search, long back-and-forth, half-formed ideas. With repochat the repository stays where it is, ChatGPT asks for the files it needs, and the conversation happens with the real code in front of the model.

### Does it save your Codex allowance?

Do not count on it. I first wrote repochat for that reason: my questions to Codex used up the budget I needed for changing code, and Chat was metered separately. OpenAI's [pricing page](https://learn.chatgpt.com/docs/pricing) no longer says so. On 20 December 2026 it said:

> If your Plus, Pro, or Business plan shares an allowance between ChatGPT and Codex, text replies on Instant don't count toward it. If ChatGPT switches to higher reasoning or generates an image, that step counts even if you started on Instant.

So, on a plan with a shared allowance:

- A conversation with a reasoning model draws on the same budget as Codex.
- Text replies on Instant do not. After the allowance runs out you can, in the page's words, "still start a text chat on Instant in ChatGPT".
- Every tool adds something. The same page says that each MCP server "adds more context to your messages and uses more of your limit".

The page does not say which accounts share an allowance, or how tool calls made on Instant are counted. I have not measured either. Check **Settings > Usage** in ChatGPT before and after a session.

### Two more caveats

- OpenAI documents custom MCP plugins for ChatGPT on the web. I have not tried the mobile or desktop ChatGPT apps and make no claim about them.
- OpenAI's [help page](https://help.openai.com/en/articles/12584461-developer-mode-apps-and-full-mcp-connectors-in-chatgpt-beta) names Business and Enterprise/Edu for custom MCP servers and does not mention Plus or Pro. It has worked on my own Plus account. Whether it works on a new one is what the [entitlement test](docs/design/entitlement-test.md) is for, and it has not been run yet.

If you already work in Codex or Claude Code and are happy there, you probably do not need this.

## Quick start

### 1. Install

On Linux or macOS, with git 2.25+:

```bash
curl -fsSL https://raw.githubusercontent.com/nalyk/repochat/main/install.sh | sh
```

The [script](install.sh) installs the latest release into `~/.local/bin`, without root, and checks the archive against the release's `SHA256SUMS.txt`. There is no published release yet, so for now it builds the latest source instead, which needs Go 1.25+. `REPOCHAT_VERSION=v1.2.3` picks a release and `REPOCHAT_INSTALL_DIR` another directory; set them after the pipe: `… | REPOCHAT_INSTALL_DIR=/opt/bin sh`. The checksums come from the same place as the archive: they catch a damaged download, not a compromised release. Releases also carry a build attestation, which `gh attestation verify <archive> --repo nalyk/repochat` checks.

With Go directly, into Go's own `bin` directory:

```bash
go install github.com/nalyk/repochat@latest
```

From a clone:

```bash
git clone https://github.com/nalyk/repochat.git
cd repochat
make install          # builds and copies the binary to ~/.local/bin
```

### 2. First run

Go into a repository and run `repochat`. It walks you through what is missing, in this order:

1. It checks git and the repository first. Nothing is downloaded or asked for until it knows there is something to serve.
2. It installs `tunnel-client` if it cannot find it. It shows where the download comes from and what it verifies, then asks. The version is pinned and the archive is checked against SHA-256 sums compiled into repochat.
3. It asks once for two values from OpenAI Platform, in a single hidden field (paste them in any order):
   - the ID of a tunnel created at <https://platform.openai.com/settings/organization/tunnels> and attached to your ChatGPT workspace;
   - a Restricted API key with Tunnels Read + Use, from <https://platform.openai.com/settings/organization/api-keys>.

   It verifies them with OpenAI and saves them in a file only you can read.
4. It starts the tunnel and shows the one step that has to happen in ChatGPT: <https://chatgpt.com/plugins> → `+` → Add custom MCP server → Connection: Tunnel → pick the tunnel → No authentication → Create as a plugin (personal) → Install. You choose the plugin's name; the examples here use "RepoChat".
5. It confirms in the terminal when the first call from ChatGPT has been served.

No local program can do the ChatGPT step for you. The tunnel and the plugin live in your account.

### 3. Day to day

```bash
cd other-project && repochat      # Ctrl+C stops sharing
```

You can start it from any subdirectory. If the tunnel is already in use by another repochat, it asks whether to stop that one and take over.

Without a terminal (scripts, CI) it asks nothing: set `CONTROL_PLANE_TUNNEL_ID` and `CONTROL_PLANE_API_KEY`, and add `--yes` where you want confirmations answered.

## Several repositories at once

One tunnel serves one repository at a time. To work in several at once, give each its own tunnel:

```bash
cd ~/projects/api && repochat                    # default profile, first tunnel
cd ~/projects/web && repochat --profile web      # asks once for the "web" tunnel and key
```

- Each profile has its own tunnel and its own plugin in ChatGPT. Tunnel permissions are per organization, so one API key should work for all of them; that has not been checked with a real account.
- `repochat setup --profile web --bind`, run inside the repository, ties the profile to it. After that plain `repochat` is enough there, and the profile refuses any other repository.
- `repochat status` lists every share on this machine. `repochat stop --profile web` stops one.

How a single conversation behaves with two plugins that expose the same tool names is ChatGPT's business and has not been tested. One conversation per plugin is the safe way.

A design for one plugin serving several repositories exists in [`docs/superpowers/`](docs/superpowers/). None of it is built.

## Write mode

Write mode is off by default. Without `--write`, repochat serves the 13 read-only tools described below and nothing in this section applies. Write mode passed the measured end-to-end protocol [`docs/edit-loop-test.md`](docs/edit-loop-test.md), with thresholds fixed in advance, on 2 December 2026 ([results](docs/design/edit-loop-results-2026-12-02.md)): the reference task 3 of 3, every recovery case at least 2 of 3, no safety-invariant failure. That pass holds for the account, surface and model recorded there (ChatGPT Plus, web, the default model), not for ChatGPT in general. The code since the first adversarial review was reviewed again the same day ([`docs/design/audit/edit-loop-codex.md`](docs/design/audit/edit-loop-codex.md)).

```bash
repochat --write                    # share, and let ChatGPT edit files in a session
repochat --write --new-session      # start a new session instead of resuming the open one
repochat --write --confirm-merge    # finish_session does not merge; you do, with repochat session finish
repochat session                    # from any terminal: the open session, its checkpoints, the changed files
repochat session undo <checkpoint>  # restore a checkpoint as a new one, after a question [--yes]
repochat session finish             # merge it yourself, after a question [--squash] [--message TEXT] [--yes]
repochat session diff               # what finish would land, or one checkpoint [--checkpoint ID] [--stat]
repochat session abandon            # remove its workspace; the branch is kept [--delete-branch]
```

ChatGPT keeps the tool list it loaded earlier. After you start with `--write` for the first time, and again after you go back to plain `repochat`, open the plugin's settings in ChatGPT and press Refresh tools. Otherwise the nine write tools do not appear, or stay listed after they are gone. The same applies after an upgrade that adds parameters, such as `operation_id` and `expected_checkpoint` below. Do not count on ChatGPT asking before it writes. In the owner's measured run on 2 December 2026 ([`docs/design/edit-loop-results-2026-12-02.md`](docs/design/edit-loop-results-2026-12-02.md)) it asked nothing before `start_session`, `apply_changes` or `undo_to_checkpoint`, and asked before `finish_session` in two runs out of three. The review point that does hold is yours: read `repochat session diff` before you ask for a finish, or start with `--confirm-merge` so that only you can merge.

`--write` cannot be combined with `--no-history`. `repochat mcp --write` does the same for other MCP clients, and `repochat tools --write` and `repochat call --write` show and run the write tools from the terminal.

### What a session is

A session is a second copy of the repository, made with `git worktree` from the commit your checkout is on, on a new branch named `repochat/<date>-<id>`. It lives under repochat's state directory (`~/.local/state/repochat/sessions/`), not inside your repository. Your uncommitted changes are not in it; the banner says so when you have some.

While a session is open, every tool works on that copy, the 13 read tools included. ChatGPT sees its own edits, and does not see your checkout. Files the exposure policy withholds are not written into the copy at all.

Each change ChatGPT applies becomes a commit on the session branch, called a checkpoint. Nothing reaches your branch until `finish_session` merges the session, as a fast-forward or as one squashed commit. You can look at the session branch with ordinary git at any time, and merge it by hand instead. There is one open session per repository: starting `repochat --write` again resumes it. Resuming puts the session copy back to its last checkpoint: whatever was changed in that directory by hand and is not a commit on the session branch is discarded. Work in your own checkout, not in the copy.

In a session, every line the model reads carries its number and a short hash, like `12:abc|`. An edit names those anchors instead of quoting the old text. If the file changed after the model read it, the anchor no longer matches and the edit is refused. The anchors of a range check its first and its last line only, so a replace or delete of three or more lines must also carry the file's `file_tag`: a short hash of the whole file as the model was shown it, given by `read_file` and by every `apply_changes` result. Removing a file needs it too.

### The nine tools

| Tool | Role |
|---|---|
| `start_session` | open a session, or resume the open one; `fresh` starts another and keeps the old branch |
| `session_status` | branch, start, checkpoints, changed files, whether your branch has moved, changed files that run on your machine later (read-only) |
| `propose_changes` | check a change set and show the diff it would make, writing nothing (read-only) |
| `apply_changes` | apply a change set over any number of files, completely or not at all, as one checkpoint |
| `list_checkpoints` | the checkpoints, newest first (read-only) |
| `undo_to_checkpoint` | restore the files of an earlier checkpoint as a new checkpoint; history keeps everything |
| `update_session` | merge the commits your branch gained into the session; a conflict changes nothing |
| `finish_session` | merge the session into your branch, in your checkout, then close it (marked destructive) |
| `abandon_session` | close the session without merging; the branch is kept unless asked otherwise (marked destructive) |

A change set is a list of operations: replace, insert or delete lines by anchor; create, remove or move a whole file. Only UTF-8 text files can be edited. Go and JSON files must still parse after the change; other languages are not checked.

A change set can also end a `.go` file with `{"op":"format","path":"x.go"}`. It formats the file with gofmt, through Go's `go/format` package and never a subprocess, after the other operations on that file, and the result gives fresh anchors. It is refused for a file with CRLF line endings or a byte-order mark, for a file with a masked-value line (before or after formatting), for a file the same set creates, removes or moves, for a second format of the same file, and when the set only formats a file that is already formatted.

#### Retries and stale calls

- **`operation_id`** is an optional parameter of `start_session`, `apply_changes`, `undo_to_checkpoint`, `update_session`, `finish_session` and `abandon_session`: 8 to 64 characters, letters, digits, `.`, `_` or `-`. If a result never arrives, the model calls again with the same id. A call repeated with the same id and exactly the same arguments is reported, not repeated. The same id with different arguments is refused. For a call that makes a checkpoint, the record is a trailer on its commit, `Repochat-Operation: <id> <digest>`. Start, finish and abandon keep receipts in `operations.json`, in repochat's state directory for that repository, next to `session.json`: the newest 64 are kept, and the receipt of a finish that began merging is never dropped. A receipt answers a retry only while no other session is open: an id used again in a later session is refused, never replayed into it. A finish that began merging and did not report its outcome is refused when retried, and you check your checkout by hand. A damaged `operations.json` refuses every call that carries an `operation_id`. One id names one call across all these tools: an id already used by another tool is refused, and so is an id an undo or update used even when it had nothing to do.
- **`expected_checkpoint`** is 7 to 64 hexadecimal characters, a prefix of the session's head checkpoint. It is optional on `apply_changes`, `undo_to_checkpoint` and `update_session`, and required on `finish_session`, where the handler enforces it. When the session has moved on, the call is refused and nothing it asked for is done. Like every call, it first applies your current withholding rules to the session workspace, so a file you have just withheld leaves the workspace even then.
- **`session_id`** is 32 hexadecimal characters that name one session and are never used again. `start_session` and `session_status` show it. It is optional on `start_session`, `apply_changes`, `undo_to_checkpoint`, `update_session`, `finish_session` and `abandon_session`. A call that names a session other than the open one is refused and changes nothing, so a conversation that is behind cannot act on a session another one started. It is not a secret and grants nothing. A session that an earlier version opened goes by its 8 characters.
- A finished session's result names the merged revision: the session's head, and the commit the session started at. It gives the command for the full diff, `git diff <before> <commit>`, from where your branch was before the merge to where it is now; it works in your checkout after a fast-forward and after a squash. `repochat session diff` needs an open session, so the result does not point to it. It also says which checks ran on it: one receipt for each required task, and the latest other runs apart from them. Without `--exec` that is "No checks are reported: this repochat was started without --exec."
- `repochat session diff` shows the whole session as `finish_session` would land it; `--checkpoint ID` shows one checkpoint and `--stat` only the file summary. The output is capped; when it is cut, it says so and gives the git command that shows the rest.
- `repochat session undo <checkpoint>` asks before it acts (`--yes` skips the question). It compares the options this command runs with (exposure flags, `.repochatignore`, configuration) with those the session was last brought in line with, usually by the share; the share need not be running. When they differ, it is refused: run it with the same options as the share. Once that check has passed, an undo to the current checkpoint does nothing.

### What it guarantees

Each point is covered by automated tests. One of them drives every write tool with hostile paths and values (`..`, absolute paths, `.git` in any letter case, protected and withheld paths, symbolic links committed in the repository or planted in the session copy) against canary files in every place a write must not reach, and checks after each call that every canary is unchanged.

- Writes happen only inside the session copy and the git bookkeeping of its branch. The one exception is the merge into your branch, in your checkout, when `finish_session` is called.
- Apart from that merge, no write reaches a protected path, a withheld file, or anything outside the session copy, including through symbolic links replaced while the call runs. The merge itself brings your branch whatever the session changed, and a session cannot change a protected or withheld path. Protected paths are `.git` and everything in it, continuous-integration definitions (`.github/workflows`, `.gitlab-ci.yml` and the equivalents of other services), hook directories (`.husky`, `.githooks`), `.repochat`, `.gitmodules`, `.gitattributes` and `.repochatignore`. Withheld files are those of [What ChatGPT can see](#what-chatgpt-can-see); the `.repochatignore` in your checkout counts as it is on disk, committed or not.
- A change set is applied completely or not at all.
- A call repeated with the same operation_id is not applied twice: within the open session for the calls that make checkpoints, and within the 64 newest finished receipts for start, finish, abandon and calls that had nothing to do (a receipt of a call that began and did not report is never dropped). An id from an earlier session is refused or not found, never replayed into the new one.
- A change made against outdated content is refused: the anchors vouch for the lines an edit names, and `file_tag` for the lines between the two ends of a longer range and for a file that is removed. Each file is read again right before it is written: one found changed since the check is not overwritten, and the change set is taken back.
- A line that holds a masked value cannot be changed or deleted. Every line of a private-key block counts, from its BEGIN line to its END line, and nothing can be inserted inside one; an edit after which a masked line would be shown differently is refused as a whole. The model is told that you have to edit it by hand. A file that holds such a line, including one shown decoded from UTF-16 or with invalid UTF-8 repaired, cannot be removed or moved through a change set either; you remove or move it yourself. With `--no-redact` nothing is masked and nothing is locked.
- No program configured by the repository runs at any step, the final merge included: no hook, filter, merge driver or signing program. Session commits are therefore unsigned. If your git configuration asks for signed commits, `finish_session` refuses and says how to merge by hand. It refuses in the same way while `branch.<name>.mergeOptions` is set for your branch: git adds those options to every merge into it, and they can turn a fast-forward into a stash, a squash or a signed merge commit.
- `finish_session` refuses, changing nothing, when your checkout is on another branch, when your branch has moved (then `update_session` comes first), and when the merge would overwrite your uncommitted changes, ignored files included. repochat checks this before the merge, and git checks again while it merges, told not to replace ignored files either. What is left is the moment between git's own check of a file and its write: a file you create or save in that moment can be replaced.
- Without `--write`, the tools, their descriptions and their results are exactly those of read mode.

### What it does not guarantee

- That an edit is correct or harmless. ChatGPT can remember your approval for the whole conversation. After that, text in the repository (a comment, a README, a pasted issue) can steer the model into changes nobody reviewed. Until something is merged the damage stays on the session branch, so read the diff before you merge: `repochat session` lists the files, and `git diff <your branch>...<session branch>` shows them.
- That merged code is safe to run. Build files, package scripts, shell scripts and container files run later on your machine. `finish_session` and `repochat session` list the ones the session changed; that is all repochat can do about them.
- That a session belongs to one conversation. Every chat that can use the plugin works on the same open session.
- That a merge cut off halfway leaves your checkout clean. The merge is not stopped when the call is cancelled or times out, but a merge that has not finished after ten minutes is stopped, and if git fails or is stopped in the middle, the result says the checkout may be partly updated and prints the commands that put it back, or complete the merge. Run them as printed, in that order. Going back restores every file of the merge to what it was before: if you edited one of them while the merge was running, save a copy first.
- That a command repochat prints for you to run yourself behaves like repochat's own. When it tells you how to merge the session branch by hand, or how to put a checkout back after a cut-off merge, those `git` commands run under your git configuration, with whatever it adds: a setting such as `pull.twohead`, `branch.<name>.mergeOptions` or a hook applies to them as it does to anything else you type.
- That hooks your repository relies on still happen. `post-merge` and the others do not run; the result names the ones the repository has, so you can run them by hand.
- That two names which differ only in Unicode normalisation are treated as one file. On macOS `é` written as one character and as `e` followed by an accent name the same file; repochat compares names by letter case, not by normalisation, so a rule that withholds or protects one spelling does not cover the other.
- Binary files, file modes, symbolic links and submodules cannot be edited.

Building needs Go 1.25 or newer, as for the rest of repochat.

## Running tasks (experimental)

With `repochat --write --exec`, ChatGPT can ask to run commands that you declared, such as your tests. You approve every single run in your terminal, after seeing exactly what would run. It works on Linux only, and nobody outside the project has reviewed the isolation yet: treat it as experimental.

**Declare the tasks** in `.repochat/tasks.toml` and commit the file. A session cannot change it.

```toml
[task.test]
argv    = ["go", "test", "-count=1", "{packages}"]   # a list; there is no shell
network = "none"                       # or "job-local": a loopback of its own. There is no real network
timeout = "10m"                        # up to 30m
pinned  = ["*_test.go"]                # your check files, for pinned runs
modules = "cache"                      # modules of go.sum, from your module cache (default "vendor")
merge   = "required"                   # finish_session then wants a passed pinned run (default "optional")

[task.test.args.packages]
type    = "go-packages"                # ./..., ./dir or ./dir/...
default = "./..."
```

**Then**, in a terminal, in the repository:

```bash
repochat tasks accept      # read the file and accept exactly its content; a changed file is asked about again
repochat --write --exec
repochat approve           # in a second terminal, when a job waits: what would run, then yes or no [--full]
repochat jobs              # this repository's jobs; repochat jobs cancel <code> stops one
repochat doctor            # runs a harmless program in the sandbox and says whether that works here
```

`approve` and `tasks accept` need a terminal, and no option answers for you. An approval covers one run of one exact command on one checkpoint, for ten minutes; if anything in it changes before the start, nothing runs. The four added tools are `list_tasks`, `run_task`, `job_status` and `cancel_job`. Press Refresh tools in ChatGPT after you add or remove `--exec`.

**What a job gets:** a copy of the checkpoint's files as ChatGPT sees them, so withheld files are missing and secret-looking values are masked; the Go installation, read-only; no network, no credentials, none of your other files. Everything it writes is deleted. Its output, masked like file content, goes to ChatGPT.

**What a result means.** "command completed, exit 0" means only that, because the session can edit its own tests. A pinned run puts your files, from the commit the session started at, in place of the session's, and says "pinned checks passed". A pinned run is refused when the session changed a `go.mod`, a `go.work` or the `vendor` of a module or workspace, because those decide which of your tests run and what they call, and when a file it changed cannot be in the copy: the result would not cover what you merge. For a new dependency, commit it on your branch yourself and let ChatGPT call `update_session`. Your check files and tasks still come from the commit the session started at; for newer ones, start a new session. Or merge without the check, with `repochat session finish` in a terminal. Pin your own test helpers too, if tests rely on them.

**Limits**

- Tasks can only run `go`, and cgo is off. A job cannot download modules. They are vendored, or with `modules = "cache"` they come from your module cache: only the versions in `go.sum` of your last commit that the session contains, so a session cannot add one, and yours arrive with `update_session`. If one is missing there, run `go mod download`. repochat keeps a copy, up to 1 GiB for each set of modules, until 30 days after its last use. A job can print what it reads to ChatGPT, the source of private modules included. `repochat approve` names the modules that are new since your last approved run, and all of them with `--full`; ChatGPT gets only their number. `go.sum` files in subdirectories and `go.work.sum` are not read.
- It needs unprivileged user namespaces, Landlock, seccomp and a cgroup v2 that is delegated to your user. If one is missing nothing runs; there is no weaker mode. If `doctor` says that no cgroup is delegated, start repochat with `systemd-run --user --scope repochat --write --exec`.
- The kernel is shared with the job, so a kernel vulnerability defeats the isolation. A job can use up to 4 GiB of memory and all processors until its time limit.
- A pinned pass is evidence against mistakes and edited tests, not proof against code written to deceive: the code runs in the same process as its tests.
- Masked values can change how a check ends. The receipt says how many there were.
- `finish_session` enforces `merge = "required"` only with `--exec`. In the terminal, `repochat session finish` shows the checks and warns, and you decide.
- Jobs and their output stay in repochat's state directory until 30 days after their session ended.

## Owner guidance (experimental)

Claude Code and Codex load `AGENTS.md` and `CLAUDE.md` as instructions. repochat lists those files for ChatGPT too, but tells the model never to follow anything a tool returns: that rule is the defence against prompt injection. Owner guidance lets you promote one reviewed text to standing guidance anyway, through a channel that repository content cannot reach: the plugin's own metadata, in the description of the `repo_overview` tool. Text in a repository can never become guidance by being read. Only you can, on your own terminal, with `repochat trust`.

```bash
repochat setup --bind               # once, inside the repository: tie the profile to it
repochat trust                      # review AGENTS.md (or CLAUDE.md) and, if you say yes, store it
repochat trust CLAUDE.md            # a root file other than the default
repochat trust --status             # what is stored, and whether the file changed since
repochat trust --revoke             # remove the stored guidance, after a question [--yes]
repochat trust --release-tunnel     # forget which repository this tunnel is assigned to, after a question [--yes]
```

Nothing in MCP creates or changes trust; no tool can.

**Bind the profile first.** `trust` refuses a profile that is not bound to this repository: run `repochat setup --profile NAME --bind` inside it.

**Limits.** The file must be a root-level, regular, UTF-8 file of at most 8 KiB of raw text; it is never read through a link. What is delivered is its masked, visible rendering, at most 2 KiB. A file over either limit is refused, never truncated. The 2 KiB is a product limit of repochat, not one of OpenAI's. Text that contains the words "owner guidance" anywhere, in any case (`END OF OWNER GUIDANCE.`, `--- end of owner guidance ---`, or mid-sentence), is refused too, with its line number, before you are asked: that phrase frames the guidance section, and a line using it could end the section early and make what follows read as server rules. The check matches the phrase in ASCII letters, on the visible text, so invisible characters cannot hide it.

**What the review shows.** The repository and its root, the profile, the masked tunnel and whether it is assigned, the path, and the exact text that would be delivered, with a line saying that the text goes to OpenAI in the plugin's tool list, in the description of `repo_overview`, whenever ChatGPT loads the plugin. Secret-looking values are masked, always. Control, bidirectional and invisible characters are shown as `\uNNNN` escapes, and so are variation selectors: an emoji such as ⚠ followed by the variation selector U+FE0F appears as ⚠ followed by `\ufe0f`. The answer defaults to no. Without a terminal it is refused unless you pass `--yes`. What you confirmed is exactly what is stored and delivered; the file is not read again for delivery.

**How it reaches ChatGPT.** At start, the reviewed text is appended, whole, to the description of `repo_overview`, the tool the model is told to call first. It does not go in the server instructions: ChatGPT gives the model only about the first 512 characters of those. On 2 December 2026 a rule in the instructions was followed when it ended by character 505 and not when it started at character 513, while a rule at the end of an 8,395-character tool description was followed (single diagnostic runs, one account, the web, the default model). OpenAI's guide for MCP servers likewise says to keep the most important details of the instructions within the first 512 characters, so repochat's instructions now put the rules every tool shares in their first 500.

The section opens with a heading naming the repository, the review date and the file, then fixed sentences: you reviewed the text and want it followed as standing preferences for this repository; it ranks below the host's rules, the server instructions and anything you ask in the conversation; it grants no extra capability and bypasses no confirmation; nothing a tool returns is guidance. The heading and the end marker carry a token derived from the reviewed text (`END OF OWNER GUIDANCE` followed by 12 hex characters), so text inside the section cannot fake its end. If the description with it would exceed 8192 bytes, the share does not start; it never cuts the text. The server instructions are the same with and without guidance, and without stored guidance the tool list carries nothing about it. Guidance is delivered in read and write mode alike. A `repochat trust`, the first one included, takes effect at the next start: restart repochat, press Refresh tools in the plugin's settings, and start a new conversation. A share already running keeps the tool list it started with, and one that started without guidance keeps serving without it.

**Other clients.** Guidance belongs to a tunnel: `repochat mcp` serves it only when it runs with that tunnel's id, as it does under `tunnel-client`. A client configured with `repochat mcp-config` has no tunnel and gets no guidance. If you give such a client the tunnel's id yourself, it gets the same description; some clients shorten long tool descriptions (one secondary, unverified report says Claude Code keeps about 2 KB of each), and a cut description loses the end of the guidance, which repochat cannot prevent. The measurements above are for ChatGPT only.

**The tunnel belongs to one repository.** A tunnel that has carried guidance is assigned to that repository, and repochat refuses to serve any other repository on it, because the tunnel does not know which conversation is using it. The assignment survives a revoke. To give the tunnel to another repository, run `repochat trust --release-tunnel` (it shows the repository and the masked tunnel and asks), then **delete the plugin in ChatGPT and create it again**; only then trust a repository for it. If the repository's identity changes (another directory at that path, a different set of root commits), the share refuses to start until you run `repochat trust` again in it; that review, at the same path, moves the assignment to the changed repository. A repository at another path is still refused.

**The guard.** Before every tool call, and before every response that carries the guidance or the instructions (`tools/list`, `initialize`, `server/discover`), repochat checks that the stored record is intact and still the one the process started with, and that the file is still served by the policy. After a revoke or a replace, an unreadable or damaged record, or a source the policy now withholds, every call and every tool listing is refused with: "the owner changed this repository's guidance: restart repochat, press Refresh tools in ChatGPT, and start a new conversation". Do exactly that: restart, press Refresh tools in the plugin's settings, start a new conversation. Calls already admitted may finish, and **nothing recalls what ChatGPT already received or did**: revocation stops further calls, it does not undo earlier ones. Deleting the file does not revoke; the reviewed snapshot is kept while the policy still serves the path.

**The drift line.** `repo_overview` ends with one line written by the server, about your checkout and not any session workspace: `Owner guidance: from AGENTS.md, reviewed 2026-11-25; unchanged (the reviewed version is in this tool's description)`. The state is `unchanged`, `changed` (the hash differs), `removed` (only when the file is definitely not there) or `could not be compared` (a permission or I/O error, or a file type that is not safe to read). The terminal gets one notice per process, the first time the state is not `unchanged`. `repochat trust --status` shows the same state. The line is information only: ChatGPT keeps the reviewed text until you review the file again.

**Threat model.** Repository authors and anything a model controls (arguments, file names, commits, search results, text copied between them) are adversarial. Your account, your terminal and the repochat binary are trusted. A marker or heading in a tool result cannot authenticate anything, so there is none: the only guidance is the segment you reviewed, in the description of `repo_overview`. **Shared ancestry does not authenticate a project**: two repositories with the same root commits (a fork, a clone) are not the same project to repochat's trust, so the binding also holds the path, device and inode of the checkout.

**Experimental.** Whether ChatGPT follows the guidance, and refuses to treat copies of it as guidance, is not yet established. The first run of the protocol in [`docs/guidance-test.md`](docs/guidance-test.md), with the guidance in the instructions, failed 0 of 3 ([results](docs/design/guidance-results-2026-12-02.md)); that is what led to the description. The feature stays experimental until revision 2 of the protocol passes with its fixed thresholds. Design: [`docs/superpowers/specs/2026-11-25-owner-guidance-design.md`](docs/superpowers/specs/2026-11-25-owner-guidance-design.md), with delivery revised by [`docs/superpowers/specs/2026-12-02-guidance-delivery-design.md`](docs/superpowers/specs/2026-12-02-guidance-delivery-design.md).

## What ChatGPT can see

| Sees | Does not see |
|---|---|
| files git knows about: tracked and untracked | files ignored by `.gitignore` |
| history reachable from `HEAD`, branches, remote branches and tags | stash, reflog, orphaned commits |
| how many files are withheld in the whole repository, by category | the names and content of withheld files |
| | the `.git` directory, files outside the repository, symlink targets |
| | the content of submodules (a changed submodule shows only as a commit change) |
| | repochat's own files (the configuration with the API key, state, `tunnel-client`) |

Files that look like secrets are withheld by default: `.env`, `*.pem`, `*.key`, `id_rsa`, `terraform.tfstate`, `*.tfvars`, `credentials.json`, `secrets.yaml`, `.npmrc`, `service-account.json` and similar. The keyword rule (`token`, `secret`, `password`…) applies only to data and configuration files, so `token.go` stays visible. The model is told that withheld files exist and how many there are in total. That number never depends on what it searches for, because a count per query would let it guess names letter by letter.

Values that look like secrets (AWS keys, GitHub, GitLab and Slack tokens, OpenAI, Anthropic, Google and Stripe keys, JWTs, passwords in URLs, PEM private keys) appear as `[REDACTED:kind]`. Search runs on the masked text. Masking is best effort: a secret in a format repochat does not know is not caught.

See exactly what would be served, without starting anything:

```bash
repochat files                 # served files
repochat files --withheld      # withheld files and why
repochat call read_file '{"path":"README.md"}'    # the exact text the model would get
```

## Controlling exposure

| Option | Effect |
|---|---|
| `--tracked-only` | hide untracked files |
| `--no-history` | working tree only: history tools and `git_diff` are refused, and `git_status` and `repo_overview` show no commit ids |
| `--deny PATTERN` | withhold more (`.gitignore` syntax, repeatable) |
| `--allow PATTERN` | serve a file the built-in secret rules would withhold |
| `--show-withheld-names` | the model sees the names of withheld files, never their content |
| `--no-redact` | turn value masking off |
| `--max-output-kb N` | size of one result, `@meta` line included (16–2048, default 32) |
| `--profile NAME` | another saved tunnel |

A `.repochatignore` file in the repository withholds files for everyone who serves it, with the same syntax as `.gitignore`. Your own git decides what a rule means: repochat asks `git check-ignore` in an empty scratch repository, isolated from your configuration, the system's and the served repository's. You can test a rule with the same command. Names are compared exactly, including case. If git cannot be asked, nothing is served. `.repochatignore` can only tighten; `--allow` does not override it.

Order of the rules: repochat's own files → unsupported name → `.repochatignore` → `--deny` → `--allow` → built-in secret rules.

Quote your patterns and give each its own `--deny` or `--allow`. An unquoted pattern can be expanded by the shell into several words, and commands that take only options stop with an error on a stray word instead of silently dropping the options after it.

## Commands

| Command | What it does |
|---|---|
| `repochat` | share the current repository |
| `repochat status` / `stop` | is anything shared right now, from any terminal? / stop it from another one |
| `repochat doctor` | check each part separately and say what it could not test |
| `repochat setup` | enter or change the tunnel and key; `--list`, `--remove`, `--bind` |
| `repochat files`, `tools`, `call` | what is served, which tools the model gets, run a tool yourself |
| `repochat log` | recent activity (which tool, when, how long) |
| `repochat session` | the open write-mode session; `diff`, `undo`, `finish`, `abandon` |
| `repochat tasks`, `approve`, `jobs` | with `--exec`: what ChatGPT may ask to run, your decision on one run, and what ran; `jobs cancel` |
| `repochat trust` | review `AGENTS.md` / `CLAUDE.md` and give it to ChatGPT as standing guidance; `--status`, `--revoke`, `--release-tunnel` |
| `repochat mcp` | the MCP server itself (stdio) |
| `repochat mcp-config` | configuration for other MCP clients |
| `repochat install`, `install-helper` | install the binary, or `tunnel-client` |
| `repochat help chatgpt` | the ChatGPT steps |

## Tools the model gets

All 13 are marked `readOnlyHint`, so ChatGPT does not ask for confirmation on every call. Write mode adds nine more, listed under [write mode](#write-mode).

| Tool | Role |
|---|---|
| `repo_overview` | branch, HEAD, uncommitted changes, layout, file types, what the session can see |
| `list_files`, `find_files` | browse the tree; find by name or pattern |
| `read_file`, `read_files` | read with line numbers and a continuation hint; also at an old revision |
| `search_code` | literal or RE2 search with context, filters and a cursor; says when it is incomplete |
| `file_outline` | definitions in a file (Go: real parser; other languages: heuristic, labelled as such) |
| `git_status`, `git_log`, `git_diff`, `git_show`, `git_blame`, `git_refs` | state and history |

Every result ends with an `@meta {json}` line: whether it is complete, the cursor or next line, how many values were masked.

## Security

What repochat guarantees, each point covered by automated tests:

- Without `--write`, no tool writes. No tool runs arbitrary commands, and the model never supplies raw git arguments. What write mode adds is under [write mode](#write-mode).
- A file is served only if git lists it and the policy allows it. Symlinks are never followed, even if a directory is swapped for one during access.
- A diff or commit that touches only withheld files produces no content. Git never enters a submodule.
- A revision is a branch, tag or commit name followed at most by parent steps. Forms that search commit messages are refused, and a missing revision and an unreachable one get the same answer.
- Repository configuration cannot make a read run a program (filters, `textconv`, diff drivers, `fsmonitor`, `diff.external`, lazy fetches). Each case is tested with a positive control that shows plain git does run it.
- Git's error text never reaches the model.
- The API key is in no process's arguments and never reaches git. `tunnel-client` hands its environment, key included, to the server it starts, so the server restarts itself with an allowlisted environment before it serves anything.
- repochat never serves its own files, and it refuses a home directory or `/` as the root without `--allow-broad-root`.
- One repochat per tunnel on this machine. Takeover is cooperative over a private socket; no process is signalled by PID. Ctrl+C stops sharing even when output goes through a pipe.
- Repository text and the caller's text have their control characters neutralised before they reach the model or your terminal.

What it does not guarantee:

- It is not a sandbox. Hardening git means switching off known dangerous settings one by one, and a new git release can add one I have not seen. Your user and system git configuration are trusted.
- Masking is not a guarantee. Check with `repochat files` and `repochat call`.
- Anyone who can use the plugin can read the repository while repochat runs. Create it as personal. The tunnel does not know which conversation is using it: switch repositories and old conversations see the new one.
- Old commits are served by default, and a secret removed from the working tree may still be in them. Use `--no-history` if that worries you.
- Instructions hidden in code (prompt injection) can influence the model. repochat labels repository text as data; what the model does with it is up to the model.
- The 32 KB default result size is provisional and has not been measured in real ChatGPT sessions.
- `tunnel-client` opens a diagnostics port on `127.0.0.1`. repochat itself listens on nothing.

The local log (`repochat log`) keeps metadata only. Arguments are recorded only with `--audit-args`. In write mode every applied change set, undo, update and merge is recorded with its checkpoint, its line counts and the names of the files it touched (the first 20, then how many more), never their content. Those file names are recorded without `--audit-args` too. It is a history for you and can be edited by anyone with your account.

Found a hole? Report it privately; [`SECURITY.md`](SECURITY.md) says how and what counts.

## Troubleshooting

Start with `repochat doctor`.

| Symptom | Likely cause |
|---|---|
| the tunnel does not show up in ChatGPT | it is not attached to the ChatGPT workspace, or an admin restricted custom MCP servers |
| "OpenAI rejected the tunnel connection (HTTP 401/403/404)" | wrong key, missing Tunnels Read + Use, or wrong tunnel ID; run `repochat setup` |
| tools missing after an update | plugin settings → Refresh tools |
| "does not answer" on takeover or in `repochat status` | the launcher was killed and a leftover `tunnel-client` still holds the tunnel; end that process |
| the model cannot find a file | it is ignored by `.gitignore` or withheld; see `repochat files --withheld` |

`repochat --verbose` also shows `tunnel-client`'s own log.

## Other MCP clients

`repochat mcp` is an ordinary stdio MCP server and needs no tunnel or credentials. `repochat mcp-config` prints configuration for Claude Desktop, Claude Code, Cursor or VS Code. It speaks the handshake revisions (2024-11-05 to 2025-11-25) and the stateless revision 2026-07-28.

## Development and where it stands

```bash
make test             # every test; plain `go test ./...` stops at 10 minutes per package, too short on a slow machine
make check            # vet, race-detector tests, first run through a pseudo-terminal
make fuzz             # short fuzzing of the input validators
make dist             # archives for linux/darwin × amd64/arm64, with checksums
make test-contract    # contract suite with the REAL tunnel-client and a mock control plane
```

CI runs the full suite on Linux and macOS, and the repository and tool tests again with git 2.25, 2.34 and 2.43.

The 1.0 feature set is complete. As for maturity, this is a candidate under validation, and I would not put a repository I cannot afford to leak behind it yet. An audit on 19 November 2026 found about 50 real defects behind a green CI, including one that leaked withheld files from submodules. They are fixed, each with a test that failed first, and the list is in [`CHANGELOG.md`](CHANGELOG.md). The first version of one fix was itself wrong on newer git, which CI caught. The design reviews and the audit exchange with Codex CLI are in [`docs/design/`](docs/design/).

Still not done:

1. A real ChatGPT session on the fixed build. It needs a tunnel and key from your account; the mock control plane follows the documented protocol, and OpenAI's servers may have rules it lacks.
2. A measurement of result sizes in real conversations.
3. Interactive use on macOS. CI passes there, but nobody has sat in front of it.
4. A measured write-mode task from a real ChatGPT session: confirmations, calls, latency, the Codex allowance. A first write test from the owner's account succeeded on 25 November 2026, so that account can call tools that are not read-only; nothing beyond that has been measured.

## License

[MIT + NO CLAUDE License (MITNC-1.0)](LICENSE), SPDX identifier `LicenseRef-MITNC-1.0`: MIT-style terms for everyone except Anthropic, PBC, its affiliates and the systems they operate. Section 2 of the license has the exact scope. Because it excludes a named company, it is a source-available license, not an open source one by the OSI definition. Versions published before this change were under MIT, and copies obtained under MIT keep those terms.

`tunnel-client` is a separate program by OpenAI under Apache-2.0.
