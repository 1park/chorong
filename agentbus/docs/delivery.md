Read this when a message stays held, a retry might have sent it twice, or a paste landed in a draft.
Everyday send and reply commands are in [the agentbus guide](../README.md).

# Delivery and user drafts

Paste delivery requires an **empty composer**. This is an adapter
precondition, alongside "not blocked" and "has an agent". If the
composer cannot be read, it counts as not empty. A hold for a user draft
is temporary and expected. It never counts as a retry.

The herdr adapter reads the pane with ~herdr agent read <pane> --source
visible~ and parses the input box for Claude Code, Antigravity, and Codex.
Codex delivery requires a readable empty composer in an unfocused pane
at the bottom of its viewport. Codex has no submission hook that can
preserve a newly typed draft. Input may still change after the last
observation. Held messages stay queued, and `status` shows one of these:

- `held: user draft in composer`: the user has typed text and not
  submitted it, or the box is in `!` shell mode.
- `held: draft-unknown`: the screen did not parse or could not be read,
  including when the bottom of the buffer has no input box either. It
  is also the reason when the visible read found no input box and the
  pane is not scrolled up: a box in the buffer is then an old one from
  the scrollback and the real screen is something else, such as a
  dialog. The same holds when herdr does not report the scroll position.
- `held: pane scrolled up`: the visible read found no input box, ~herdr
  pane get <pane>~ reports the pane scrolled up
  (`scroll.offset_from_bottom` above 0), a read of the bottom of the
  buffer (~herdr agent read <pane> --source recent~) found a box, and
  the pane is focused. The user may be reading the scrollback, so the
  message stays held until the visible read finds the box.
  `--source recent` reads the bottom of the buffer and does not follow
  the scrolled viewport. An unfocused scrolled pane is judged by the
  box at the bottom: empty is delivered, text there is
  `held: user draft in composer`. Set `scrolled_pane = "hold"` in the
  config to hold every scrolled pane, focused or not, until the box is
  visible again. The default is `"unfocused"`. The expiry notice of a
  queued hub message follows the same setting. This setting applies to
  Claude Code and Antigravity. Codex always holds a scrolled pane. A kind with no parser is delivered unless it is
  focused (`held: pane focused`), scrolled or not, as before.
  A box in the buffer is not trusted when more than four lines follow
  its bottom rule, because a menu or dialog is drawn under it. That is
  `held: draft-unknown`. A dialog of four lines or fewer under an old
  box can still be taken for the current box.
- `held: pane focused`: an agent kind with no parser, while the pane is
  focused. It is delivered once the pane is unfocused. An empty Claude Code or
  Antigravity composer can be delivered to while focused. A focused
  Codex pane stays held.
- `held: ambiguous`: `herdr agent prompt` failed and the text may already
  be on screen. The next pass reads ~herdr agent read <pane> --source
  recent~ and the composer before it pastes again. The composer of a
  scrolled pane is read from the bottom of the buffer, as above. This
  message's own
  envelope header, `[agentbus <id>`, is not a user draft. In the recent
  scrollback, the message is `delivered` with
  `detail=confirmed-after-ambiguous` and is not pasted again. In the
  composer, not yet submitted, the retry presses Enter only. Nowhere on
  screen, it pastes once more. `[agentbus m-1` does not match
  `[agentbus m-10`.
- `held: ambiguous-unverified`: that check could not read or parse the
  screen, so the message is not pasted again. `status` shows the reason.
  `doctor` prints `ambiguous-unverified: <id> to <to>`.

A composer that holds another message's envelope, or a real user draft,
stays `held: user draft in composer`. A retryable refusal
(`transport refused`) is a definite miss and is pasted again.

The composer is read again right before the paste. A draft that
appeared in between holds the message until the next pass. The
`deliver_attempt` event with `detail=composer-empty-at-check` shows the
check ran. The race narrows but cannot close. `delivered` logs how long
the message was held. `--ttl` still applies to a held message.

Messages queued behind a held message are ~held: waiting for an earlier
message <id>~, where `<id>` is the message in front. That is the reason
logged for them, including after the front message is released. They
are not logged as a user draft.

A hold that lasts `hold_notice_after` (default 10m; `"0s"` sends none)
sends the sender one notice through the same path as an expiry notice.
The notice names the message id, the recipient, the hold reason, and
`agentbus status <id>`. A message waiting behind another uses its own
waiting reason, which names the front id. An anonymous sender is not
notified; the daemon logs `hold_notice_skipped`. Each message is told
at most once, and a restart does not send the notice again.

The prompt guard from `agentbus install-hooks` catches what the race
lets through. A prompt with an envelope header (`[agentbus m-`) after
other text is a bus message pasted into a user draft. The guard blocks
that submit (via `UserPromptSubmit` in Claude Code or `PreInvocation`
with `terminationBehavior: "terminate"` in Antigravity). The client
keeps the whole text in the input box, and the block reason tells the
user to delete the `[agentbus m-…]` part and submit again. The bus
re-queues the message by its id, logs a `requeued` event, and holds it
as `held: user draft in composer` until the box is empty. If the bus
cannot re-queue it, the reason says so, and the copy in the input box is
the only one. A prompt that starts with the envelope is a clean delivery
and passes.

# Retry keys (`--client-id`)

`--client-id <machine>:<ulid>` makes that accept idempotent for the
sender handle. The id is at most 64 characters from `[A-Za-z0-9._:-]`
and contains a colon. Local `send` and `reply` generate one when
`--client-id` is omitted and reuse it if they redial a daemon that was
not listening yet. A failure after the request was written is not sent
again. The error names that call's client id, `agentbus status <client-id>`,
and for `send` also `agentbus log --since 1m --name <recipient>`. `reply`
uses the original sender in that log command. A retry with the same id, body, and recipient
returns the original message id and state and creates nothing. `--json`
prints `id`, `state`, and, on that retry, `duplicate: true`. Text output
stays `<id> <state>`. A different body or recipient is a conflict and
stores nothing. The id is kept with the message, including across a
daemon restart, for as long as the message is retained and at least 7
days. `status <client-id>` resolves to that message. `status` and `show`
print `client_id` when one is set. A repeated accept appends a `dedupe`
log event. A client can append log events through the daemon with their
original timestamps; those lines are marked `origin: client`.

# SendMessage hook and prompt guard

`agentbus install-hooks [--agent <claude|antigravity|all>]` installs
hooks into the target agent's user-level config (defaulting to
`claude`). It never writes a project's `.claude/` or `.agents/` files:

- **`claude`** (default): writes a `PreToolUse` hook on `SendMessage`
  (`$HOME/.claude/hooks/agentbus-sendmessage.sh`) and a
  `UserPromptSubmit` hook
  (`$HOME/.claude/hooks/agentbus-userpromptsubmit.sh`) into
  `$HOME/.claude/settings.json`.
- **`antigravity`**: writes a `PreToolUse` hook on `send_message`
  (`$HOME/.gemini/config/hooks/agentbus-sendmessage.sh`) and a
  `PreInvocation` hook
  (`$HOME/.gemini/config/hooks/agentbus-preinvocation.sh`) under the
  `"agentbus"` entry in `$HOME/.gemini/config/hooks.json`.
- **`all`**: installs both Claude Code and Antigravity hooks.

The `SendMessage` / `send_message` hook lets the tool call proceed,
records a bypass event, and exits 0. If `agentbus` is not on `PATH`, or
the bus is down, the hook exits 0 and the tool call is unchanged (for
Antigravity `PreToolUse`, `agentbus hook` emits `{}`).

In Claude Code, when the `SendMessage` target is a registered name, or
the handle or pane id of an agent that holds one, the hook also prints a
hint using `hookSpecificOutput.additionalContext` with no permission
decision, so Claude Code adds the hint to the agent's context and still
runs the call:

```text
This recipient is coord/primary on agentbus. Next time use: agentbus send coord/primary "..."
```

A handle that holds several names gives the first in name order. A pane
id held in two sessions, or any other target, gives no hint. The bypass
event keeps the raw target in `name` and the bus name in `resolved`, so
`agentbus log --event bypass` shows who should have been addressed. The
lookup reads only the registry. If the daemon is down, fails, or takes
longer than one second, the hook prints nothing (or `{}` for
Antigravity) and exits 0.

`agentbus prompt-hook` auto-detects Claude Code (`UserPromptSubmit`) and
Antigravity (`PreInvocation` with `lastUserInput` and `conversationId`).
It blocks a prompt only when an agentbus envelope follows other text, as
described under "Delivery and user drafts". On a fresh block in
Antigravity it emits `injectSteps` with an `errorMessage` and
`terminationBehavior: "terminate"`, and on retry or `!agentbus-pass` it
injects a `systemMessage` step. If `agentbus` is not on `PATH`, the
prompt goes through. Running `install-hooks` again updates the entries
in place. Other hooks and settings are kept.


## Codex 5-hour quota watcher

The quota watcher is an opt-in, read-only observer for one managed Codex
TUI. Start a separate App Server with a private same-user Unix socket. The watcher checks both socket ownership
and the connected peer UID.
Attach a TUI you are explicitly enrolling with `codex --remote unix://PATH`
(or `codex resume --remote unix://PATH THREAD`). The watcher requires
that exact endpoint in the running Codex process, the local Herdr handle
for that same thread, the expected App Server account ID, and the quota
bucket ID. Read the account ID from `account/rateLimits/read` on that
endpoint. A plan name or quotapace profile does not identify the account
or the bucket. Leave existing unmanaged TUIs on their current server.

Run the watcher from another terminal. It sends status to stdout.

```sh
agentbus codex-recover --watch \
  --socket /absolute/private/codex.sock \
  --handle herdr:local/THREAD/PANE --thread THREAD \
  --account ACCOUNT_ID --bucket codex
```

Use `--turn TURN_ID` in place of `--watch` to diagnose one recent known
failure. A watcher primes from current history on startup. After a transient
observation error, it keeps its latest good observation and rechecks the
same thread and account before accepting a recent failure newer than that
observation. A failure in the same second qualifies only when the watcher
previously observed the exact turn in progress. A changed binding stops
the watcher. It accepts terminal
usage-limit failures with one text input and no recorded assistant or tool
items. It requires
a uniquely exhausted 5-hour window and an observed weekly window in the
matching bucket. After the expected reset it verifies a fresh account
read, ordinary usage permission, the advanced 5-hour window, and all
previously observed quota windows. Unknown spend-control or usage evidence
keeps the turn manual. It then checks that the thread is still idle with
the same failed turn, the App Server queue is empty, and the TUI composer
passes the existing draft guard. The local state directory deduplicates
readiness reports for the same failed turn across watcher processes.

A readiness report means the known turn can be considered for manual
resume. The watcher never sends text, starts a turn, writes the App Server
queue, consumes a credit, or changes limits. In an isolated 0.177.3 fixture,
an exact `thread/queue/start` was rejected while another turn was active,
but the pending item from `thread/queue/add` still ran after that turn.
A `turn/start` call can also race with a newly active turn. Only a person
resumes work in the TUI. Approval waits, local drafts, a newer active turn,
login changes, other quota windows, and unclear bindings remain manual.
No real account's natural 5-hour reset has been verified.


### Verify Codex delivery

For a readable local Codex rollout, agentbus matches the delivered
message envelope to a user entry and follows that entry's exact turn
ID. A final assistant reply in the completed turn confirms processing.
An explicit abort of the same turn displays `delivered-unprocessed`
with reason `codex-aborted`. This status does not trigger authentication
recovery or automatic resend. The rollout alone may leave quota,
authentication, network, and other failure details ambiguous.
