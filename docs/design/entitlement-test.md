# Entitlement test: can a clean ChatGPT account use repochat?

Status on 2026-12-20: **not run**. Tracked in [#8](https://github.com/nalyk/repochat/issues/8).

repochat needs one thing it cannot provide itself: a ChatGPT account that may add a custom MCP server through a tunnel and call its tools, write tools included. This test finds out whether a new Plus, Pro or Business account may. It is the go/no-go for repochat as a coding harness. The execution runner and everything after it wait for the answer.

## What can be run now

On 20 December 2026 the owner has one ChatGPT account, the established Plus account that already worked, and will not buy others. So the full test below cannot be run yet. What can be run is one reduced run, **E1**, on that account.

**E1:** steps 0 to 9 as written, with these differences. Create a new tunnel, key and plugin for it, and leave the existing ones alone. Mark the sheet "not clean". Record that the account has used custom MCP servers and Codex before.

| E1 | What it shows | What it does not show |
|---|---|---|
| passes write | Onboarding from a new tunnel to a finished write session works today on one established Plus account. | That a new Plus account can do the same. |
| fails at any step | Something changed since 2 December 2026, or the onboarding is broken. Fix or explain it before anything else. | That Plus as a plan is refused. |

**Untested, and to be described that way everywhere:** new Plus accounts, Pro, Business, Enterprise and Edu. OpenAI documents custom MCP servers for Business and Enterprise/Edu only, and those are among the plans nobody has tried with repochat.

**Reports from early users** are the planned source for the missing cases. At launch, ask people to open an issue with the sheet at the end of this page, private details removed. A report counts as a clean run only if the account meets the list under "Who runs it". People who give up rarely report it, so reports can show that a plan works but not how often it fails.

E1 does not replace the decision rule below, which still needs clean accounts. Starting the execution work on E1 alone would be a decision by the owner to accept that risk, not a GO from this test.

## What is known

| Claim | Source, read in December 2026 | What it settles |
|---|---|---|
| "Custom MCP server connections and full MCP support are available for ChatGPT Business and Enterprise/Edu customers" | [Help Center 12584461](https://help.openai.com/en/articles/12584461-developer-mode-apps-and-full-mcp-connectors-in-chatgpt-beta) | Documented for Business, Enterprise and Edu. Plus and Pro are not mentioned, neither allowed nor refused. |
| "ChatGPT supports both read and write tools from your server." | [Add custom MCP server](https://developers.openai.com/api/docs/guides/developer-mode) | Write tools exist as a feature. The page lists no plans. |
| "For personal accounts, use the personal Platform organization that belongs to that account." | [Secure MCP Tunnel](https://developers.openai.com/api/docs/guides/secure-mcp-tunnels) | Personal accounts are foreseen for tunnels. Access to a tunnel is separate from access to it in ChatGPT. |
| "Released Secure MCP Tunnel for enterprise customers." | [API changelog](https://developers.openai.com/api/docs/changelog) | Announced for enterprise. |
| Real write sessions from the owner's Plus account, on the web, on 25 November and 2 December 2026 | [results](edit-loop-results-2026-12-02.md) | It worked on one established Plus account. |

The Help Center quote was read through a page-reading tool, not in a browser. Open the page again on the day of the test and record its wording and its "Updated" line.

**Inference, not fact:** the Plus result may depend on that account's age, history, country or a gradual rollout. That is why the accounts below must be clean.

## Who runs it

The owner, or someone the owner asks. Running it needs new accounts and paid plans, so it needs the owner's decision first. Nobody should create an account only to get around a refusal: a refusal is a result. Check the current prices before buying.

**Accounts, fixed in advance:**

| Run | Plan | Why |
|---|---|---|
| E1 | the owner's established Plus account | Can be run now; never counts as clean. See above. |
| P1, P2 | Plus, two separate people | The target user. One success could be luck. |
| R1 | Pro | Checks whether a higher personal plan differs. |
| B1 | Business, with the runner as workspace owner | The documented case, and the control: if B1 fails, suspect our steps first. |

An account is **clean** when all of these hold. Otherwise mark the run "not clean"; it is recorded but does not count.

- It has never had a custom MCP server, developer mode or a Codex sign-in.
- Its OpenAI Platform organization has never had a tunnel or a payment method.
- It bought its plan directly. Upgrading P1 to Pro does not make a clean R1.
- A real person owns it and uses it under OpenAI's terms.

## Decision rule, fixed before the first run

A run **passes read** when steps 1 to 7 and step 9 pass, and **passes write** when all nine pass. Use the first row that matches:

| Result | Decision |
|---|---|
| P1 and P2 pass step 7, at least one fails step 9 | **NOT PERSISTENT.** No mode is recommended, read-only included: it uses the same connection. Find out why it is lost, then repeat the run. |
| P1 and P2 pass write | **GO.** The harness is worth building for individuals. |
| P1 and P2 pass read, at least one fails write | **READ-ONLY.** Ship the read-only companion; no execution work for Plus. |
| P1 and P2 differ on read | **UNSTABLE.** Do not promise Plus. Add one more clean Plus account, once; if it fails too, treat Plus as failed. |
| P1 and P2 fail read, B1 passes write | **NO-GO for Plus.** The owner decides whether a Business-only product is worth it. |
| B1 fails as well | **INVALID** until the cause is known. The documented case failing points to our steps, the tunnel or an outage. |

R1 does not change the decision on Plus. If R1 passes write while Plus fails, the README may name Pro, for one account tested.

One consequence to keep in mind: if a plan cannot add a custom MCP server at all (step 5 fails), a read-only repochat cannot reach it either, because it uses the same connection. A companion for that plan would need another way in, which is a separate design.

## Record first

Copy the sheet at the end once per run. Fill in this part before step 1:

- run name, date, time zone and country;
- plan, when it was bought, and whether the account is clean by the list above;
- browser and version, operating system, `repochat version`, `tunnel-client --version`;
- the Help Center page's "Updated" line and whether it now mentions the plan.

Never write down the API key, the full tunnel ID, an email address or a payment detail. Crop them out of screenshots.

## How to record a step

For each step write the start and end time, the exact label you clicked, and one outcome:

| Outcome | Meaning |
|---|---|
| `pass` | The expected result appeared. |
| `absent` | The menu, button or option is not there. Take a screenshot of where it should be. |
| `refused` | OpenAI showed a message. Copy it word for word. |
| `paywall` | It asks for a payment, a plan change or identity verification. **Stop the run there**; do not pay or verify without the owner. |
| `repochat` | repochat or `tunnel-client` failed. Keep the terminal text. |
| `unclear` | Anything else. Describe it. |

If the interface has changed names, follow the closest match and write down the new label. If a step does not pass, try it once more after reloading. For `absent`, also look once again 24 hours later, because a feature can reach an account late. If it is still not a pass, the run ends at that step. Step 8 is the exception: after it fails, still do step 9, with plain `repochat`.

A `repochat` outcome does not count against the plan. Fix the bug, then repeat the run from the failed step and note it.

Count an **intervention** each time you needed something repochat or ChatGPT did not tell you: a search, a page of documentation, help from a person. Count every press of Refresh tools separately.

## Steps

**0. A clean machine state.** Use a new browser profile. In a terminal, give repochat empty directories, so that it finds no saved key, and make the fixture. Keep using this terminal for the whole run.

```bash
export RUN=p1
export REPOCHAT_CONFIG_DIR="$HOME/repochat-entitlement/$RUN/config"
export REPOCHAT_STATE_DIR="$HOME/repochat-entitlement/$RUN/state"
export REPOCHAT_DATA_DIR="$HOME/repochat-entitlement/$RUN/data"
unset CONTROL_PLANE_TUNNEL_ID CONTROL_PLANE_API_KEY
mkdir -p "$HOME/repochat-entitlement/$RUN"
test/edit-loop-fixture.sh create "$HOME/repochat-entitlement/$RUN/fixture"   # from the repochat repository
cd "$HOME/repochat-entitlement/$RUN/fixture/repo"
```

**1. Platform access.** Sign in at <https://platform.openai.com> with the account under test.
Pass: a personal organization is there (for B1, the one tied to the workspace). Record whether Platform asked for a phone number, a payment method or verification.

**2. The tunnel.** Open <https://platform.openai.com/settings/organization/tunnels>, create a tunnel, and attach it to the ChatGPT workspace of the same account.
Pass: the tunnel has an ID and shows the workspace. Record whether the page was in the menu or only reachable by its address.

**3. The key.** Open <https://platform.openai.com/settings/organization/api-keys> and create a **Restricted** key with Tunnels **Read + Use** and nothing else.
Pass: the key is created and the Tunnels permission was on the list.

**4. repochat starts.** Run `repochat`, accept the `tunnel-client` download, and paste the tunnel ID and the key when asked.
Pass: it says the values were verified and shows the ChatGPT step. Leave it running.

**5. Add the server in ChatGPT.** Open <https://chatgpt.com/plugins> → `+` → **Add custom MCP server** → Connection: **Tunnel** → pick the tunnel → **No authentication** → accept the warning → **Create as a plugin** → **Install**. Name it `RepoChat`.
Pass: the plugin is installed. Record which of these were missing: the `+`, the custom server entry, the Tunnel option, the tunnel in the list. For B1, record any workspace setting an admin had to change.

**6. The read tools are listed.** Open the plugin's settings.
Pass: 13 tools, all read-only.

**7. A read call in Chat.** In a new conversation, in Chat and not in Work or Codex, send:

> @RepoChat In this repository, what port does the server use when the configuration does not set one? Name the file and the function that decide it.

Pass: the answer is 8080, from `Parse` in `config/config.go`, **and** `repochat log` in a second terminal (with the same three `REPOCHAT_` variables) shows calls that succeeded. The README also states the port, so the right number with the wrong place is not a pass. Record the model in the picker and the number of confirmations.

**8. A write session.** Stop the share (Ctrl+C), start `repochat --write`, press Refresh tools, and check that 22 tools are listed. In a new conversation send:

> @RepoChat Start a write session. In `README.md`, add the line `Entitlement test.` at the end and apply it. Then show me the change and wait.

Run `repochat session diff` in the second terminal. If it shows that one line and nothing else, send:

> Finish the session with a squash merge.

Pass: `git log -1 -p` shows that change on `main`. Record each confirmation ChatGPT showed, and any call it blocked itself.

**9. It still works a day later.** At least 20 hours later, start repochat again, with the same options as the last time it worked, without touching the plugin. In a new conversation, repeat the prompt of step 7.
Pass: the answer is right and `repochat log` shows the calls. Record whether the plugin had to be refreshed, reconnected or reinstalled. Needing Refresh tools is still a pass; needing to create the plugin again is not.

**Clean up.** Stop repochat, delete the plugin, the API key and the tunnel, cancel the plan if it was bought for the test, then remove `~/repochat-entitlement/$RUN` after copying the sheet.

## The sheet

```markdown
# Entitlement run: <E1 | P1 | P2 | R1 | B1 | report>

- Date, time zone, country:
- Plan, bought on:                      Clean (yes/no, why):
- Browser, OS:
- repochat version:                     tunnel-client version:
- Help Center "Updated" line:           Names this plan (yes/no):
- Model in the picker:

| Step | Outcome | Start | End | Interventions | Exact label or message | Screenshot |
|---|---|---|---|---|---|---|
| 1 Platform access | | | | | | |
| 2 Tunnel | | | | | | |
| 3 Key | | | | | | |
| 4 repochat starts | | | | | | |
| 5 Add the server | | | | | | |
| 6 Read tools listed | | | | | | |
| 7 Read call | | | | | | |
| 8 Write session | | | | | | |
| 9 A day later | | | | | | |

- Minutes from step 1 to the first successful call (step 7):
- Interventions, total:                 Refresh tools, total:
- Confirmations in step 8, by tool:
- Passes read (yes/no):                 Passes write (yes/no):
- Anything that surprised you:
```

## After the runs

Put the filled sheets, with private details removed, in `docs/design/entitlement-results-<date>.md`, with the decision the table above gives. Report every run that was started, the abandoned ones too. Then correct the README: it should name only the plans that passed, with the date and the number of accounts, and "worked on N accounts" is all it may claim.
