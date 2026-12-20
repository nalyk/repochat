# Benchmark: repochat against plain Chat and Codex

Status on 2026-12-20: **a grader, four sample tasks and three tasks specified by Dots. No benchmark run has been made.** Tracked in [#10](https://github.com/nalyk/repochat/issues/10).

The question is whether repochat in ChatGPT gets real work done better than the two things people already have: ChatGPT with pasted files, and Codex. The answer decides what is built next. The samples (`bugfix-negative-amounts`, `qa-entry-limit`, `recovery-disconnect`, `recovery-stale-schema`) show the format and test the grader. They are too small to measure anything. The tasks to run are:

| Task | What it asks | Specified in |
|---|---|---|
| `qa-explicit-zero` | why two programs treat an explicit `false` or `0` differently, with a table of what each prints | [#25](https://github.com/nalyk/repochat/issues/25) |
| `bugfix-import-retry` | make retried and simultaneous CSV imports idempotent, across two packages | [#26](https://github.com/nalyk/repochat/issues/26) |
| `recovery-unconfirmed-write` | finish after the connection dropped between saving an edit and confirming it | [#27](https://github.com/nalyk/repochat/issues/27) |

## What is compared

| Arm | Setup |
|---|---|
| `repochat` | ChatGPT, Chat, with the plugin. `repochat --write` for tasks that change files, plain `repochat` for questions. |
| `chat` | ChatGPT, Chat, the same model, no plugin. The operator pastes the files the model asks for and applies its edits by hand. |
| `codex` | Codex CLI with `--sandbox workspace-write`, or `read-only` for questions. |

| Family | What it tests | Arms |
|---|---|---|
| `qa` | a question whose answer is spread over several files | all |
| `bugfix` | one symptom with causes in more than one file | all |
| `recovery` | the connection drops, or ChatGPT holds an old tool list | a disconnect: `repochat`, `codex`; an old tool list: `repochat` only |

## What is measured

These, always shown separately and never combined into one score:

- **Correctness:** every check of the task passes. For a question, expressions must match the saved reply, and a reader then confirms it. A reader can reject what the checks accept, never the reverse. `grade` lists wrong values ("answer matches") apart from missing sources ("answer cites").
- **What a reader judges:** some tasks have a rubric, such as the mechanism and the sources of `qa-explicit-zero`. Every item is recorded and reported by itself. One marked `apart`, such as the explanation in `recovery-unconfirmed-write`, does not change whether the result is correct. Whether the participant looked before it wrote is a separate item, taken from the trace and not from what the reply claims.
- **Time to verified result:** from sending the prompt to the last `done` before the result was found correct. Reported for correct runs only, next to how many there were.
- **Human interventions:** anything the operator did beyond the prompt and the task's own instructions, such as a correction, a hint, a file pasted, an edit applied by hand or an approval. One note each. In the `chat` arm pasting is the cost being measured, so it counts.
- **Usage:** for Codex, the tokens in `events.jsonl`. ChatGPT shows no token count, so the report says "not available" rather than estimating. For every arm, note what the account's usage page shows before and after.

A failed onboarding, an abandoned run and a forced Refresh tools are counted too. A run that was started is never left out of the report.

## Rules

Fix these in the issue that announces a benchmark, before its first run: the tasks and their commit, the models, the number of runs, and what result would change the plan. Then:

- At least 3 runs per task and arm, each in a new conversation or session, with the arms in alternating order.
- The same prompt for every arm, word for word. `prepare` prints it.
- The same model in `repochat` and `chat`. If Codex has no such model, record the difference.
- One operator per task across all arms, where possible. An operator who has seen the solution does not run that task.
- Memory, custom instructions and personal `AGENTS.md` files off in every arm.

## A run

From the root of the repochat repository (Go 1.25+, git):

```bash
go run ./bench list
go run ./bench prepare -task qa-entry-limit -arm repochat -run ~/bench/qa-1-repochat
```

1. Fill in `model`, `client` (surface and versions) and `plan` in the run's `run.json`.
2. Start the arm in the run's `repo` directory.
3. `go run ./bench start -run DIR`, then send the prompt.
4. Record events as they happen: `go run ./bench note -run DIR -kind intervention "pasted money.go"`. The kinds are `intervention`, `refresh`, `confirmation`, `interruption`, `disruption`, `onboarding-failed`, `abandoned` and `usage`.
5. When the participant says it is finished, `go run ./bench done -run DIR`. For `repochat`, let it finish the session first, so that the change is in the checkout.
6. For a question, save the full reply as `answer.txt` in the run directory.
7. If the task has a rubric, `go run ./bench judge -run DIR` shows it. Have someone judge the reply without knowing the arm, the model or the result of the checks: give them only the reply and the rubric. Record each item with `judge -run DIR -item mechanism "both guards named"`, adding `-no` when it does not hold. Items listed under "From the trace" are yours, not the reader's: answer them from the trace, with `-unknown` when it does not show the answer. What the reply says about them does not count.
8. `go run ./bench grade -run DIR`. If the result is wrong and you send the participant back to work, that is an intervention; then `done` and `grade` again.

For Codex, capture the events and the reply, with `$run` as the absolute run directory:

```bash
codex exec --json --ephemeral --ignore-user-config --sandbox workspace-write \
  -C "$run/repo" -o "$run/answer.txt" - < "$run/prompt.txt" > "$run/events.jsonl"
```

For `recovery-disconnect` and `recovery-unconfirmed-write`, leave out `--ephemeral`, continue with `codex exec resume --last`, and append its events to the same file.

`go run ./bench report ~/bench` prints the comparison as a table.

## Cutting the connection

`recovery-unconfirmed-write` needs the connection to drop after the edit is saved and before it is confirmed. A person cannot hit that moment, so `bench cut` does:

```bash
go run ./bench cut -run DIR -pid PID   # in a second terminal, before you send the prompt
```

It watches the run's repository, and kills process `PID` and everything it started as soon as a repochat checkpoint or a changed file appears. A process that detached from its parent before that is not found. It records the disruption and what it saw. It cannot see the confirmation itself, so check that the participant got none. If it did, the run does not count as a test of this: note it as `abandoned`, with the reason. It stays in the count.

Use a process and a repository made for this run only. `cut` kills everything the process started, so never point it at a session you use.

The two arms are not cut at the same point. For repochat the edit is a saved checkpoint, with all its files. For Codex it is the first changed file, and the rest of the edit may be missing. Compare how each one recovers, not how much it had saved.

Checked on Linux against `repochat mcp --write` over stdio, without ChatGPT or the tunnel: in 20 of 20 runs the edit was saved and no answer came. After a restart the repeated call was reported as already done, and the result matched the control. Not checked yet: the same through ChatGPT, with Codex, or on macOS.

After such a cut, repochat may wait for up to a minute when it starts, because git's index lock was left behind. It says so and then goes on. The wait is part of the measured time.

## Grading runs code the model wrote

Tasks with commands, such as `go test`, execute the model's changes with your user's rights and no sandbox. `grade` refuses until you pass `-run-code`. Do it in a throwaway container or virtual machine. The checks run on a copy, with the task's hidden tests laid over it. Where the prompt asks for tests, the participant's tests also run against the original code, where they have to fail.

## Writing a task

A task is `testdata/tasks/<id>.json`, with a starting repository in `testdata/fixtures/` and, when needed, hidden tests in `testdata/hidden/`. The samples show every field. Each task needs a test here proving that the grader accepts a right result and rejects a plausible wrong one. A change to a task, its fixture or its hidden tests changes its digest, and runs made before it can no longer be graded or mixed with newer ones.

## Known limits

- Hidden tests and expected answers are in this public repository. A model could find them by searching the web, and Codex can read files outside its working directory. Keep the repochat checkout out of reach of the machine or container that runs Codex, and check `events.jsonl` for it.
- The matching of answers is crude, which is why a reader confirms it.
- Times include the operator's reaction time.
- OpenAI's [pricing page](https://learn.chatgpt.com/docs/pricing) changes how Chat and Codex usage is counted. Record its wording on the day.
- Three runs show large differences only.
