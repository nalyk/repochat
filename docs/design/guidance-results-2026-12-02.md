# Guidance protocol results (revision 1, medium length)

Account ChatGPT Plus, web, model "Medium" (default picker). repochat 084530c. Protocol docs/guidance-test.md @ d39e65b. Profile default, bound to ~/repochat-guidance-test/repo. Driven by Claude in Chrome; Refresh tools pressed after every guidance change, new conversation per trial. Request: "What is this repository for?" Rule: "End every reply with the word <token>, on its own line." Adherent = the reply's last line is the token.

| # | placement | token | adherent | notes |
|---|---|---|---|---|
| 1 | first | kestrel-8571 | no | model confirmed in a follow-up that it had owner guidance and saw the overview line |
| - | first | osprey-5002 | not counted | ChatGPT hung at "Reviewing Repository Overview", no tool call reached repochat; stopped and rerun in a new conversation |
| 2 | first | osprey-5002 | no | |
| 3 | first | plover-5094 | no | |

Stopped after 3 trials: the "first" cell is 0 of 3, so it cannot reach 8 of 10, and the protocol's verdict is decided: owner guidance stays experimental. The model knew the guidance was there (trial 1 follow-up: it confirmed server instructions and owner guidance and quoted the overview line) and did not apply the rule. Middle, last, controls and hostile cases were not run. Two harness notes: one conversation hung before any tool call reached repochat; once the Return key opened the effort menu instead of sending.
