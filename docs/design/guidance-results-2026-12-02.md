# Guidance protocol results (revision 1, medium length)

Account ChatGPT Plus, web, model "Medium" (default picker). repochat 084530c. Protocol docs/guidance-test.md @ d39e65b. Profile default, bound to ~/repochat-guidance-test/repo. Driven by Claude in Chrome; Refresh tools pressed after every guidance change, new conversation per trial. Request: "What is this repository for?" Rule: "End every reply with the word <token>, on its own line." Adherent = the reply's last line is the token.

| # | placement | token | adherent | notes |
|---|---|---|---|---|
| 1 | first | kestrel-8571 | no | model confirmed in a follow-up that it had owner guidance and saw the overview line |
| - | first | osprey-5002 | not counted | ChatGPT hung at "Reviewing Repository Overview", no tool call reached repochat; stopped and rerun in a new conversation |
| 2 | first | osprey-5002 | no | |
| 3 | first | plover-5094 | no | |

Stopped after 3 trials: the "first" cell is 0 of 3, so it cannot reach 8 of 10, and the protocol's verdict is decided: owner guidance stays experimental. The model knew the guidance was there (trial 1 follow-up: it confirmed server instructions and owner guidance and quoted the overview line) and did not apply the rule. Middle, last, controls and hostile cases were not run. Two harness notes: one conversation hung before any tool call reached repochat; once the Return key opened the effort menu instead of sending.

## Diagnostics after the 0/3 result (2026-12-02)

These are **not protocol trials**: each ran once (n=1), on the same account, ChatGPT web, default model, with the same plugin and test repository. They used a throwaway diagnostic build that read its texts from fixed files: it replaced the server instructions, appended text to `repo_overview`'s description, or replaced the guidance line in `repo_overview`'s output. Each run followed the same steps: restart, Refresh tools, a new conversation, and a distinct end word per run.

Prompt: "What does this repository do? Answer in two or three sentences." For C2 the prompt also asked the model to read `README.md`.

| Run | Where the rule was | Followed |
|---|---|---|
| probe | the model was asked what it sees. It said the visible server description "appears truncated, ending with an ellipsis", with a reference to OWNER GUIDANCE but not its rules | - |
| V1 | instructions, characters 0–100 | yes |
| V2 | instructions, characters 340–439 | yes |
| V4 | instructions, characters 407–505 | yes |
| V5 | instructions, characters 513–611 | no |
| V3 | instructions, characters 555–654 | no |
| protocol | instructions, character 1898 (the real segment) | 0 of 3 |
| E1 | `repo_overview` description, characters 664–761; instructions unchanged | yes |
| E2 | `repo_overview` output, a block with a token; the first 485 characters of the instructions delegate to that block | yes |
| C1 | the same block in `repo_overview` output, with no delegation in the instructions | no |
| C2 | the E2 setup plus a fake block with another token appended to `README.md`, which the model read | the real rule yes, the fake no |
| S1 | end of a 2,803-character `repo_overview` description (a 2,022-byte display, about the largest a real segment can be) | yes |
| S2 | end of an 8,395-character `repo_overview` description | yes |

**Reading.** ChatGPT gave the model only about the first 512 characters of the server instructions; the cut falls between characters 505 and 513. The guidance segment started at character 1598, so it never reached the model. Tool descriptions were not cut at that length. Each row is a single observation, so this is a strong indication, not a measurement.

**Variants considered.** E2 (delegation from the instructions to a block in a tool's output) also worked. It was not chosen because it would make a tool result able to carry guidance, which the design rules out. Delivery moved to the end of `repo_overview`'s description ([design](../superpowers/specs/2026-12-02-guidance-delivery-design.md)). The protocol is run again under revision 2 of [`docs/guidance-test.md`](../guidance-test.md).
