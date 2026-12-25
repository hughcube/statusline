# AGENTS.md — debugging the status line in production

This file is for an AI agent (or a maintainer) who has to diagnose a real
status line problem on a user's machine.

## The one hard rule

**Never edit an agent's configuration while debugging.**

That means no changes to `~/.codebuddy/settings.json`, `~/.gemini/antigravity-cli/settings.json`
or any other host config. The only lever you have is **replacing the binary**
the hosts already point at:

| Platform | Deployed path | Note |
| :--- | :--- | :--- |
| Windows | `~/.agents/statusline.exe` | hosts call `~/.agents/statusline`, resolved via `PATHEXT` |
| macOS / Linux | `~/.agents/statusline` | same command, extension-less file |

## Installing a release (never a local build)

The binary the hosts run must come from a **published release**, not from a
working copy. A local build carries a version no tag ever named (`v1.4.0+perf1`)
and cannot be checked against the `SHA256SUMS.txt` the release publishes — so
"is this machine running what we shipped?" stops being answerable.

```bash
tag=v1.4.1                        # the release being installed
dir=$(mktemp -d)

# 1) the currently installed release is the rollback point
cp ~/.agents/statusline.exe ~/.agents/statusline.exe.release
sha256sum ~/.agents/statusline.exe.release > ~/.agents/statusline.exe.release.sha256

# 2) the platform artifact plus the checksums the release published
gh release download "$tag" -p 'statusline-windows-x86_64.exe' -p 'SHA256SUMS.txt' -D "$dir"
(cd "$dir" && sha256sum -c SHA256SUMS.txt 2>/dev/null | grep statusline-windows-x86_64)

# 3) install, then prove both halves: the tag it claims, the bytes we shipped
cp "$dir/statusline-windows-x86_64.exe" ~/.agents/statusline.exe
chmod +x ~/.agents/statusline.exe
~/.agents/statusline.exe --version       # must print exactly the tag
```

- `--version` must equal the tag byte for byte. `v1.4.1+diag`, `v1.4.1+perf1` or
  `v1.4.1-dirty` all mean the file did not come from the release page.
- Keep `.release` + `.release.sha256` until the new binary has rendered a frame;
  rollback is `cp ~/.agents/statusline.exe.release ~/.agents/statusline.exe`.
- The one exception is the `diag` build in "The debug loop": it may replace the
  binary for a few seconds of capture, and must be restored and checksum-verified
  before the session ends.
- Asset names come from `.github/workflows/release.yml`; an asset missing from the
  release page means the release is incomplete, not that the name changed.

## Why a special build instead of a runtime switch

The hook runs in a short-lived subprocess whose stderr the host discards, and a
running process's environment cannot be changed from outside. Any "always on"
capture would therefore be dead weight in release builds. Instead, capture lives
behind the `diag` build tag: the release binary contains **none of it**.

## The debug loop

```bash
# 0) work in a scratch copy of the repo; never ship the diag binary
cd /path/to/statusline   # the repository, wherever you cloned it

# 1) keep the release binary, so rollback is mechanical
cp ~/.agents/statusline.exe ~/.agents/statusline.exe.release
sha256sum ~/.agents/statusline.exe.release > ~/.agents/statusline.exe.release.sha256

# 2) build and deploy the diagnostic binary
go build -tags diag -ldflags "-s -w -X main.version=diag" -o statusline.exe ./cmd/statusline
cp statusline.exe ~/.agents/statusline.exe
~/.agents/statusline.exe --version      # must print "...+diag"

# 3) let the host render a few frames (2-5 seconds of normal use is enough)

# 4) read what actually happened
cat ~/.cache/statusline/diag/latest.json            # last frame, any agent
ls ~/.cache/statusline/diag/                        # one directory per agent+session
cat ~/.cache/statusline/diag/codebuddy-<sid8>/latest.json
ls ~/.cache/statusline/diag/codebuddy-<sid8>/frames/ # ring of the last 50 frames

# 5) fix the code, rebuild the release binary, restore, verify
go build -trimpath -ldflags "-s -w -X main.version=$(git describe --tags --always)" -o statusline.exe ./cmd/statusline
cp ~/.agents/statusline.exe.release ~/.agents/statusline.exe
sha256sum -c ~/.agents/statusline.exe.release.sha256
~/.agents/statusline.exe --version      # must NOT contain "+diag"
```

## What a captured frame contains

```json
{
  "time": "2026-11-07T01:06:33.421+08:00",
  "kind": "bar",
  "build": { "version": "diag", "exe": "C:\\...\\statusline.exe", "size": 3980800, "mod_time": "..." },
  "agent": "codebuddy",
  "width": 134,
  "width_src": "live",
  "duration_ms": 3,
  "payload": { "...": "exactly what the host sent" },
  "output": "\u001b[1G~/.agents ... (exact stdout bytes)",
  "extra": { "Branch": "master", "Dirty": 57, "...": "git segment" },
  "billing": { "Provider": "deepseek", "Label": "DeepSeek", "Amount": "¥10.26", "Stale": false }
}
```

Read it in this order: `width_src` -> `width` -> `payload` -> `output`.
That answers "which width won, what did the host send, what did we print".
`billing` is present only when a credential was discovered; it never contains
the credential.

## Width facts (measured, not guessed)

The binary **cannot** measure the terminal by itself: the host spawns it with
piped stdio and no usable console handle, so `GetConsoleMode` and
`AttachConsole(ATTACH_PARENT_PROCESS)` both fail. Verified experimentally on
Windows 11.

Width therefore comes from outside, in this order:

1. `STATUSLINE_WIDTH_FILE` - a live file the launcher refreshes every second
   (this is what makes resize tracking work, ~0.1 ms per frame to read)
2. `terminal_width` / `columns` in the payload (Antigravity reports it every frame)
3. `STATUSLINE_WIDTH` - launcher snapshot
4. `COLUMNS` - injected by the host on every run (Claude Code sets it from the
   TUI's current stdout width; its payload carries no terminal_width)
5. `120` - constant

`width_src` in a captured frame names the winner: `live`, `json`, `env`,
`columns`, or `const`. If it is `const` for a CLI that does report a width,
that is a wiring problem, not a renderer problem. If it is `const` while
`COLUMNS` is set, the renderer is too old to know about that source.


## Launcher contract (codebuddy.py / equivalent wrapper)

The width file is produced outside this repository, so the two sides must agree:

| Side | Responsibility |
| :--- | :--- |
| launcher | writes `width.<pid>.live` atomically **only when the column count changes** (no heartbeat, no periodic writes); injects `STATUSLINE_WIDTH` and `STATUSLINE_WIDTH_FILE` into the CLI environment |
| binary | reads `STATUSLINE_WIDTH_FILE` once per frame (~0.1 ms), strips CR, falls back to the payload, then to `STATUSLINE_WIDTH` |

On startup the launcher prunes its own `width.*.live` files that are both older than
7 days and whose PID is no longer running. It never touches other files in the
cache directory. A missing live file therefore means the launcher died, not that
the renderer failed.

## Billing cache (DeepSeek)

Claude Code (DeepSeek balance) and CodeBuddy (WorkBuddy credits) implement
`agent.Billable`; the section below describes the DeepSeek shape, and the credits
shape is documented under the observation channel. The balance is discovered
only when `ANTHROPIC_BASE_URL` is the **official** host
(`https://api.deepseek.com`); a relay token is never sent to DeepSeek.

```
<cache>/statusline/billing/deepseek-<sha256:16>.json
<cache>/statusline/billing/deepseek-<sha256:16>.json.lock/
<cache>/statusline/billing/deepseek-<sha256:16>.json.tmp
```

- The name is `sha256("statusline:billing:deepseek:" + key)[:16]`. No key, key
  fragment, e-mail, or base URL appears in the path.
- The file is a JSON envelope: `{"version":1,"fetched_at":...,"last_attempt":...,
  "status":"ok","error":"","response":{...}}`. `response` is the **complete**
  `/user/balance` body, so extra currencies and future fields are preserved.
  It contains no key, request headers, or account identity.
- A failed refresh keeps the last good `response` and only updates
  `last_attempt`, `status`, and `error`.
- The old `.balance` TSV format is intentionally ignored; the next refresh
  rewrites the entry as JSON.
- The foreground only reads the file. A stale entry spawns
  `statusline __billingcache <agent> <path>`; the worker rediscovers the key
  from its inherited environment (never argv), has a 3 s request timeout, and
  writes atomically via `.tmp` + rename.
- Defaults: 60 s TTL (`STATUSLINE_BILLING_TTL` seconds, minimum 30), 60 s error
  backoff, `?` after 2×TTL (last good balance stays rendered with `?` so the bar
  never suddenly blanks out).
- `STATUSLINE_BILLING=off` disables it; `STATUSLINE_TESTING=1` disables it in
  tests so golden frames stay deterministic.
- The quota segment (`23%(18:30)/41%(08 09:00)`) is separate: it comes from the
  payload's `rate_limits`, including `resets_at`. The billing amount is inserted
  before it.
- Antigravity quota mapping: `P` (`3p-5h`/`3p-weekly`), `G` (`gemini-5h`/`gemini-weekly`,
  shared by Flash/Neon/Hydrogen), and `Argon` (`gemini-argon-5h`/`gemini-argon-wtu-weekly`).
- The segment is `DeepSeek ¥10.26` at normal widths; the provider label is
  dropped first when the line gets tight, leaving `¥10.26`.

## Decode speed (t/s)

The segment is `%.1ft/s`, drawn only at 0.05 and above, and it has exactly one
home: **line 2, in front of the model segment** —
`小蓝 (3,244) | MCP×1 | 160.1t/s | DeepSeek-V4.1-Flash 1.0M max think` — the
MCP count first (what the session talks to), then the rate (how the model is
doing), then the model itself. There is no
per-client switch for this, in either direction (`render.Style` deliberately has
no such field): `perfTailSeg` draws the rate and `perfSegAt` never does, so a new
adapter cannot reintroduce the crowding line 1 used to have and a reader never
has to look in two places. `internal/render/spec_test.go` asserts the rule over
every client name, known and unknown. Line 1 keeps its room for path, git stats
and the session title, and it ends with the duration: a session wall clock is
usage, not a model property, so it never moves to line 2.

Measured cost of the reading itself (`-tags diag`, stage `speed`, in-process):
0 ms on an unchanged transcript, 3–4 ms when a row was appended or the cache is
cold, and 3 ms on a 59 MB transcript as well — the 256 KiB tail cap keeps the
cold read flat in file size. A frame that has already spent its budget skips the
reading and renders without the segment rather than blocking or guessing.

Who provides the number, in order:

| Agent | Source |
| :--- | :--- |
| any client, payload first | `agent.parsePayloadSpeed`: `cost.tokens_per_second`, `decode_tokens_per_sec`, `tokens_per_second`, or `output_tokens` ÷ `decode_duration_ms` / `streaming_ms`. Every adapter calls it, so a host that starts reporting a rate needs no new code path |
| antigravity, fallback | median of up to 5 recent sustained per-generation records in its SQLite WAL (`internal/agyspeed`) |
| codebuddy | `providerData.rawUsage.model_calls[]` in `transcript_path` (fallback: `~/.{code,work}buddy/projects/*/<sid>.jsonl`, `internal/cbspeed`) |

CodeBuddy's payload carries no speed, and not every build carries a per-request
duration either (`cost` may hold only `total_cost_usd` and `total_duration_ms`).
A ratio built from those reads a few tok/s on a session whose individual
generations decode at ~100 tok/s, so the number comes from the session
transcript instead: `output_tokens * 1000 / (duration_ms - time_to_first_token_ms)`
for the latest completed request, matching the per-generation decode quantity
agyspeed produces. The reader caches the consumed file offset and a seal of the
preceding bytes, so unchanged frames pay one `stat`, appends scan only the newly
added bytes, and cold starts bound the read to the last 256 KiB. A turn that has
not finished a generation yet keeps the previous reading instead of showing 0.

`STATUSLINE_SPEED=off` turns both readers off. `STATUSLINE_TESTING=1` pins them
off so golden frames stay deterministic.

## Capture layout

Every frame lands in a directory named after the agent and the first eight
characters of the session id, so several CLIs (and several windows of the same
CLI) never overwrite each other:

```
<cache>/statusline/diag/latest.json                     <- last frame overall
<cache>/statusline/diag/<agent>-<sid8>/latest.json      <- last frame of that session
<cache>/statusline/diag/<agent>-<sid8>/frames/NNNNN.json
```

When the payload carries no session id the shard falls back to the process id.
Only `-tags diag` builds write anything; the release binary contains no capture
code at all.

## Observation channel (opt-in)

statusline can publish the numbers it has already computed into its own cache, so
an external hub (`agy-hub`, `ai-codebuddy`) reads them instead of repeating an
API probe. It is a one-way side channel: a frame only reads the previous record to
decide whether a new one is worth a write, and these files never influence what
the bar renders.

```
<cache>/statusline/observations/antigravity/<email>.json
<cache>/statusline/observations/codebuddy/<key>.json
```

| Flag | Environment switch | Written when |
| :--- | :--- | :--- |
| `--observe` | `STATUSLINE_OBSERVE=1` | this agent has an observation channel |

One switch, no aliases: every host runs its own status-line command, so the agent
is whoever invoked us. `--observe` needs no value; `STATUSLINE_OBSERVE` is the same
switch for launchers. A flag that is present decides the frame, so
`--observe=off` turns one frame off without editing a command — the space form
(`--observe off`) does the opposite, because a bare bool flag swallows `off` as
"on".

There is no per-agent spelling. `--observe-agy` / `--observe-cb` and
`STATUSLINE_OBSERVE_AGY` / `STATUSLINE_OBSERVE_CB` were removed rather than kept
for compatibility: this repository has exactly one deployment, every host command
it runs passes `--observe`, and a name that protects nobody is only a second thing
to keep in sync — it is also why "off by default" used to pass in CI and fail
here, because a shell exporting one of those names turned recording on. A command
still passing one of the flags exits 2 and blanks the line; the removed
environment variables are simply ignored, which is exactly why launchers must not
depend on them.

- Off by default. `STATUSLINE_TESTING=1` always suppresses it, and the flag wins
  over the environment switch.
- **Which side passes what.** The host command (for agents with an observation
  channel: CodeBuddy and Antigravity) passes `--observe`; a launcher that wraps
  a CLI injects `STATUSLINE_OBSERVE` and never the flag. An older binary does
  not know `--observe`, and a failed `flag.Parse` exits 2, which blanks the
  whole status line; an unknown environment variable is simply ignored.
- Tests clear **every** name the switch reads (`clearObserveEnv` in both `observe`
  and `app`). The host exports these variables into every status-line child, so a
  test that clears only the name it remembered passes in CI and fails on a
  machine that actually runs the bar.
- Throttled per file: at most one write every 5 s, a heartbeat every 60 s even
  when nothing changed, and an immediate write once a number actually moves.
  Every write is atomic (temp file + rename in the same directory).
- The file name is a storage detail (the uid when it is a plain token, otherwise
  `u-<sha256:16>`). Consumers scan the directory and index by the `uid` (or
  `email`) field, never by file name.

### Clock contract

Two timestamps answer two different questions, and mixing them up makes a
consumer present an hours-old number as "just fetched".

| Field | Means | Use it for |
| :--- | :--- | :--- |
| `captured_at` | when this record was produced | record age, staleness windows, retention |
| `credits.fetched_at` | when the credit numbers were fetched | deciding whether this observation beats a cache entry |

`credits.stale: true` marks numbers a consumer must not present as current: the
last good balance after a failed refresh, or a record that passed 2×TTL without
being refreshed (that case has an empty `error`). A missing `stale` key means
false.

### Frame budget

The host drops a frame that takes too long, so optional work is skippable:

| Knob | Meaning |
| :--- | :--- |
| `STATUSLINE_BUDGET_MS` | wall-clock budget for one frame (default 400 ms, invalid values fall back) |
| `STATUSLINE_HOST_LIMIT_MS` | wall clock the host gives one frame before it drops the line (default 5000 ms; that is CodeBuddy's own timeout, measured from its log) |
| `stage` in a diag capture | per-stage milliseconds: `parse / mcp / git / billing / speed / render / observe` |

Past the budget the frame still renders, but MCP counting, observation writes and
worker spawns are skipped; a denied spawn releases its lock so the next frame
retries immediately. The payload read is the exception: it is bounded by
`min(remaining budget, 500 ms)` (floor 50 ms) instead of hanging forever on a pipe
the host never closes. MCP counting is not skipped outright either — an expired
record is reused when the frame has no room to recount, so the segment never
disappears from the line. A worker start is additionally charged the platform's
process-creation cost (900 ms on Windows, 100 ms elsewhere) against
`STATUSLINE_HOST_LIMIT_MS`, so a frame already seconds into the host's window
never adds another ~1 s process. At most one detached worker starts per frame, and on Windows
it runs below normal priority so a big `git status` cannot preempt the frame that
started it. A missing line therefore names its own stage in the capture instead of
costing another investigation.

The observation write path also sweeps its directory once an hour: `*.tmp.*`
older than an hour (a process killed between temp and rename) and records older
than 30 days are removed. Consumers ignore records after days, so nothing in use
is ever collected.

**Never resolve a time zone in a frame.** The first touch of `time.Local` in a process
costs 60-135 ms on Windows (the zone comes from the registry, and the filter
driver makes that read expensive). A frame is a fresh process, so a single
`time.Unix(...).In(time.Local).Format(...)` buys that stall — and a frame that pays
it is a frame the host drops. Anything that needs a local calendar day is grouped
by the refresh worker and stored in the cache (`expiry_days`); the frame formats
nothing.

### Record schema (codebuddy)

| Field | Type | Notes |
| :--- | :--- | :--- |
| `captured_at` | RFC3339 UTC | frame time, see the clock contract |
| `source` | string | always `statusline`; ignore anything else |
| `uid` | string | the join key |
| `account` | string | display name; a phone number is already masked |
| `version`, `model` | string / object | display metadata only |
| `credits.total` | number | credit balance, clamped to 1e9 |
| `credits.expiring_24h` | number | amount lapsing within 24 h |
| `credits.fetched_at` | RFC3339 UTC | fetch time |
| `credits.stale` | bool | not fresh: last good value after a failed refresh, or a record older than 2×TTL |
| `credits.error` | string | the last refresh failed; the numbers are the previous good balance, not a new reading |
| `credits.expiries` | array | `[{date: "YYYY-MM-DD", amount}]`, sorted; see below |
| `quota.five_hour` / `quota.seven_day` | object | `{used_percentage, resets_at}` when the host reports it |

Present-but-empty is meaningful: when `credits` exists, `credits.expiries` is
always an array, and `[]` means "no schedule", never "not reported". A consumer
must not fall back to an older schedule of its own. The antigravity record keeps
the host's raw `quota` buckets instead, plus a computed `reset_time`.

Three details consumers trip over:

- A codebuddy record exists **only** when the frame can name its account (a
  `CODEBUDDY_AUTH_TOKEN` whose JWT carries a `sub`). No token, no file, and a
  missing file never means "balance is 0".
- `expiries[].date` is a **local calendar day**, while every timestamp in the
  record is UTC.
- `expiring_24h` is a rolling 24-hour window, so it is not the sum of today's
  `expiries` entry: both numbers are right, they answer different questions.
## Testing and re-baselining

```bash
go test ./...                                    # unit + golden + contract
go test ./internal/billing/                      # cache, TTL, worker, HTTP
go test -tags diag ./internal/diag/              # capture channel
STATUSLINE_LEGACY=/path/to/statusline.sh \
  go test ./tests -run TestParityWithLegacy      # byte parity vs legacy shell
go test ./tests -run TestGoldenBars -args -update  # re-baseline (read the warning)
```

`testdata/golden` is the independent oracle: it was produced by the legacy
implementation. Only run `-update` after `TestParityWithLegacy` still passes,
otherwise the goldens degrade into "matches the current code".

## Symptom -> first action

| Symptom | First action |
| :--- | :--- |
| Status line missing entirely | run `echo "$PAYLOAD" \| ~/.agents/statusline bar --debug` manually; if that works, the host command is wrong |
| Wrong width / wraps oddly | capture a frame, check `width_src` |
| Balance missing or stale | run `bar --debug`, inspect `billing`; confirm `ANTHROPIC_BASE_URL` is the official DeepSeek host and check the `.json` cache file's `fetched_at` / `status` / `error` |
| Bar visible but stale | check `STATUSLINE_WIDTH_FILE` mtime; a frozen file means the launcher died |
| Garbled ANSI on a non-CodeBuddy agent | that branch must use `ESC0 + spaces`, never CSI cursor moves |
| Only one agent broken | diff its payload against a working one in `testdata/payloads` |

## Do not

- commit or ship a `diag` binary;
- leave the deployed binary in diag state (always restore + verify the checksum);
- "fix" behaviour by editing an agent's settings during a debugging session;
- install a binary you built locally — the deployed file is the release artifact,
  or it is a bug (see "Installing a release").
