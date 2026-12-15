# offload

A subagent for Codex and Claude Code that runs on any model you configure.
For a clearly specified task, the main agent hands offload a self-contained
brief instead of spawning a native subagent. The worker starts with a clean
context, so nothing leaks between it and the main conversation, and only its
final report comes back. The main agent keeps design decisions and final review.

- **Default profile first:** new runs inherit `OFFLOAD_PROFILE`, the default for an
  explicit `--caller`, or the configured default; explicit per-run overrides remain
  available when requested or required.
- **Local backends:** Codex CLI, Claude Code (Anthropic-compatible gateway or native login),
  and Antigravity CLI over ACP.
- **Named profiles:** a model, provider or managed Codex account, with an optional hint about which tasks it suits.
- **Persistent sessions:** resume related work and inspect previous reports.
- **macOS dashboard:** track tasks, switch profiles and manage accounts.

<img src="docs/images/codex-account-profiles.png" alt="Offload Monitor with named Codex account profiles and concurrent tasks" width="480">

## Quick start

Requires Go 1.24+ and at least one configured local backend CLI.

```sh
go install github.com/zhoushoujianwork/offload@latest
offload config
offload -d /path/to/project "Find the retry logic. Return file:line references. Do not edit files."
```

Use `offload config` to create a profile. For a Codex profile using your existing
sign-in, you can also run:

```sh
offload profile save --json <<'JSON'
{"name":"codex","create":true,"backend":"codex"}
JSON
```

Creating a profile selects it as the default. New features may require building
from the current source with `go install .`.

### Antigravity CLI

Install `agy` on your PATH and sign in once with `agy acp --login` or an interactive
`agy` session. Offload uses the existing Antigravity credentials.
[Antigravity ACP setup](https://antigravity.google/docs/cli/acp/)

```sh
offload profile save --json <<'JSON'
{"name":"agy","create":true,"backend":"agy"}
JSON
offload -p agy "Inspect this project and summarize its entry points."
offload -r <session> "Continue the previous review."
```

Leave the model and reasoning effort empty to use Antigravity's defaults.
Antigravity task runs always launch `agy acp --dangerously-skip-permissions`,
including resumes.
Pass `-w` with `offload -r` to authorize edits for a new follow-up task.
`offload resume --id` reuses the original task's saved settings.
This backend uses the default execution policy and does not enforce Offload tool
lists. Completed ACP turns record validated input, cache and output tokens for
the current run. When ACP identifies Gemini 4 Neon and reports compatible token
counts, Offload shows the Gemini API Standard cost estimate.
[Token and pricing details](docs/guide.md#cost-and-elapsed-time)

### Worker permissions

Offload's default headless task mode starts Claude Code, Codex, and Antigravity
with native approval bypass. Claude Code and Antigravity use
`--dangerously-skip-permissions`. Codex uses
`--dangerously-bypass-approvals-and-sandbox` or the equivalent app-server settings.
This applies to fresh and resumed runs. The `-w` flag authorizes file changes in
the task instructions. In default mode, a read-only instruction does not provide
filesystem containment. Explicit Claude tool controls and managed-development
runs have their own permission rules, described in the [guide](docs/guide.md#permissions).

## Everyday commands

```sh
offload profiles                         # list profiles
offload profile models agy --json        # list IDs accepted by -m for this profile
offload -p codex -json "Inspect this project without editing files."
offload -w -d /path/to/project "Apply the agreed fix and run the relevant tests."
offload -r <session> "Review the previous change for edge cases."
offload status                           # running and queued tasks
offload show <session>                   # saved reports
offload stats                            # usage and estimated costs
```

`-p` selects a profile for one task; `offload default <name>` changes the saved
default. `OFFLOAD_PROFILE` overrides that default. `offload default --caller <id>
<name>` sets a profile for runs that pass `--caller <id>`, and `offload default
--caller <id> --clear` removes it. This is a routing convenience, not access control.
The macOS App sets the Codex and Claude callers in Settings > Profiles > Caller defaults.
Resumes retain their recorded profile and account. Costs are estimates when available, not billing records.

### Multiple defaults for one caller

Create profiles using model IDs from `offload profile models <profile> --json`.
Choose one profile per subscription pool. Offload never infers quota groups from model names.
For example, with profiles named `work`, `review` and `backup`:

```sh
offload default --caller codex --pool work review backup
offload default --caller codex --json
offload --caller codex --prefer review "Review the current changes"
```

In Settings → Profiles → Caller defaults, choose the primary and use **Pool** to
add or remove alternatives. Setting a single profile from the CLI replaces the pool.
The agent reads the ordered candidates and selects an available profile for the task.
Without a preference the primary goes first. On an explicit quota error before any
tool call, Offload tries each remaining available candidate once in configured order
within the original timeout. Each attempt gets its own history entry. Only the final
result goes to stdout. Exhaustion returns a nonzero exit and `quota_exhausted`.
A terminal AGY quota warning counts even when ACP ends normally, including a
third-party usage limit. A new invocation can try a replenished pool again.

### Profile status

Settings → Profiles opens a searchable overview. Select a row to see details,
check a connection or edit the profile. The editor retains caller defaults,
profile creation, and account settings. Filters separate failures, unchecked
profiles and disabled profiles.

Claude gateways show availability without a balance estimate. A successful CLI
run or manual check records `last_success_at` for that configuration. Existing
gateways start unchecked until a matching success is recorded. The app rechecks
unavailable profiles every 30 minutes while enabled. Manual checks make a small
real model request and may incur a charge. Unchecked gateways remain eligible
after verified choices in an unpinned caller pool.

### Subscription usage

For an AGY profile, click the quota badge in Settings → Profiles to see the
group, remaining percentage and local reset time for each window, the last
update, and a Refresh button. The running app refreshes every five minutes.
Switching Offload off suspends queries. These reads use `agy usage --json` and
the ACP model catalog, without sending a model prompt.

* `offload profiles --json` reads the cache. Append `--refresh-quota` to force a refresh.
* `offload default --caller codex --json` refreshes if needed. Each AGY candidate
  exposes `quota.status`, `group`, `buckets`, `updated_at` and, when known,
  `remaining_fraction` (the minimum across windows) and `retry_at` (the latest
  reset among exhausted windows). Agents prefer more quota among suitable models.
* Fresh zeros exclude candidates from unpinned caller runs, even with `--prefer`.
  If all are exhausted the command exits 1 before sending a prompt and reports
  the earliest known recovery. Runtime quota errors also trigger a refresh.
* Unmapped or ambiguous models show unknown. Stale data never blocks a run.
  Profiles use the local AGY login and share one private cache at
  `$XDG_CONFIG_HOME/offload/agy-quota.json` (default `~/.config/offload/`).
  Refresh after changing the native login.

Explicit `-p`, `-m`, `OFFLOAD_PROFILE`, resumes, named threads and exclusive events
files pin a single attempt. After tool use, inspect partial work before continuing.
Other failures, including generic rate limits, do not trigger a switch.

**Execution scope:** default-policy Codex workers bypass approvals and sandboxing.
`-w` communicates write intent; it does not enforce a filesystem boundary. Give
workers a clear task and authorization scope. See [permissions](docs/guide.md#permissions).

## Codex account profiles

Use one profile per account, such as `codex-work` and `codex-personal`.
In the app, open **Settings → Profiles**, choose Codex, then **Sign in…** or
**Import…**. Use **Link…** to share an existing private OAuth `auth.json` instead.
Select the account and save the profile.

```sh
offload accounts add work                # device sign-in
# Or: offload accounts import work < /path/to/auth.json
# Or: offload accounts link work /absolute/path/to/auth.json
offload profile save --json <<'JSON'
{"name":"codex-work","create":true,"backend":"codex","codex_account":"work"}
JSON
offload -p codex-work "Your task"
```

Each managed account keeps private configuration and sessions. Imports copy
credentials; links share only `auth.json`, including external atomic refreshes.
Linking can create an account or convert an existing one with a private recovery
backup. Only Codex's file credential store is supported (verified with Codex CLI
0.167.0). Sharing the file does not serialize concurrent network token refreshes;
avoid refreshing the same account concurrently in multiple clients.

The [agent skill](skills/offload/SKILL.md) tells supervising agents to omit `-p`
and use the active default. Compatible account fallbacks are used only when the
user requests or authorizes them; quota errors never trigger silent rotation.
[Account setup and routing details →](docs/guide.md#managed-codex-accounts)

## Agent integration

Go hosts can import [`pkg/execution`](pkg/execution) to run the same worker in
process, without launching the Offload CLI. See the [package goals and usage
boundary](docs/execution-pkg.md) and [API details](docs/execution-pkg-detail.md).
Host task policy, session serialization, delivery and memory remain with the
calling application.

```sh
offload install-agent
```

Installs the skill and delegation instructions for Codex and Claude Code.
Start a new agent session to load them. Explicit user instructions, including
turning delegation off, take precedence.
[Integration options →](docs/guide.md#set-up-codex-and-claude-code)

### Offload running in Codex

Codex summarizes two Offload runs in the conversation on the left. The durations
(227 s and 528 s) come from Offload. The `min ago` labels in Codex's Subagents
panel on the right show relative timestamps for the waiter entries.

![Codex conversation with two Offload run durations and the Subagents panel showing relative timestamps](docs/images/codex-offload-run.png)

## macOS app

Download the Apple silicon or Intel app from [Releases](https://github.com/zhoushoujianwork/offload/releases).
The app includes its own CLI; updating a standalone CLI does not update the app, and updating the app does not change a standalone CLI.
Settings > App lists both, with paths and versions, and can replace a plain standalone copy after you confirm.
Release installation requires confirmation and verifies the downloaded bundle.
The app is ad-hoc signed and not notarized.

For local development:

```sh
make dev          # build, replace the whole App + CLI, and restart
make dev-build    # build only
```

Dev builds display `-dev.<timestamp>.<commit>` and append `.dirty` for uncommitted
changes. `make dev` installs to `~/Applications/Offload Monitor.app`, requests a
normal quit and verifies a new process. Save current work first; it never
force-kills the app. [Development updates →](docs/guide.md#fast-local-development-updates)

## Documentation and development

- [User guide](docs/guide.md): configuration, scheduling, JSON interfaces, limits and troubleshooting.
- [Monitor task controls](docs/monitor-task-controls.md): live output, per-run Stop and explicit Resume.
- [Execution transcript](docs/execution-transcript.md): live and replayable conversation for supervisors.
- [Agent skill](skills/offload/SKILL.md): delegation workflow and account selection.
- [Development and checks](docs/guide.md#development): repository layout and CI commands.
- [Release packaging](docs/guide.md#release-downloads): assets, signatures and updater verification.

[MIT License](LICENSE)

macOS App 运行期间会自动串行复测失效的 profile：启动时先刷新列表，失效至少 30 分钟后才尝试，此后每项至少间隔 30 分钟。关闭设置窗口不影响复测；没有失效项时不会发起模型调用。**Offload 总开关关闭时（设置 > Offload，或 `offload disable`）自动复测和手动 Check profile 都不会启动，也不会产生模型调用；重新开启后恢复。**仅关闭设置窗口、退出界面或停用 Agent 技能都不能代替总开关。设置中的 **Check profile** 可检查任意 profile，**Check all unavailable** 可立即检查所有失效项（会产生最小真实模型调用），并显示进度及取消按钮；取消不会由 App 改写可用状态。
