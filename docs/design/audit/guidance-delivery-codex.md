# Adversarial review of guidance delivery (2026-12-02)

Reviewer: Codex CLI 0.167.0, read-only, reasoning effort high. Scope: `git diff 1a83245..91ebe74`. Prompt: [guidance-delivery-prompt.txt](guidance-delivery-prompt.txt). Raw answer: [guidance-delivery-codex.json](guidance-delivery-codex.json).

**Findings: none.**

What the reviewer did:
- Read the source and checked each of the six guarantees.
- Ran read-only source assertions: the heads are 405 and 470 code points, the rules are in order, `WriteInstructions` is unchanged, and the safety clauses are kept.
- Its sandbox could not create a Go build cache, so it ran no Go tests. They pass here: `go test ./...`, at 91ebe74.

**Suspicion: an admitted listing is sent after the guard latches.** A `tools/list` already admitted can wait behind a slow call in a batch, or in the output queue, and be sent with the old segment after another request has latched the guard. This was not executed.
- Disposition: **accepted as a documented limit, not fixed.**
- Why: the design and the README say calls already admitted may finish, and that nothing recalls what the host already received. The window is one in-flight response.
- The host's own cache, set by `ttlMs`, is a larger version of the same limit.
