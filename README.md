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
offload accounts login codex work
offload models --refresh
offload config                           # choose the default model
offload -d /path/to/project "Find the retry logic. Return file:line references. Do not edit files."
```

The macOS App also registers accounts and Claude gateways in Settings → 账号.
For a legacy Codex profile using your existing
sign-in, you can also run:

```sh
offload profile save --json <<'JSON'
{"name":"codex","create":true,"backend":"codex"}
JSON
```

Creating a Profile selects the legacy Profile default. New features may require building
from the current source with `go install .`.

### Antigravity CLI

Install `agy` on your PATH. Use `agy login` for an unbound profile or create an isolated account in 设置 → 账号.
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
offload models --json                    # model IDs and the accounts offering them
offload --model MODEL_ID "Inspect this project without editing files."
offload models default MODEL_ID          # default for new tasks
offload models account catalog ACCOUNT_ID --json --refresh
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
default. `OFFLOAD_PROFILE` overrides that default. For legacy Profile routing, `offload default --caller <id>
<name>` sets a profile for runs that pass `--caller <id>`, and `offload default
--caller <id> --clear` removes it. This is a routing convenience, not access control.
Choose the global default in Settings → 模型. In Settings → 账号, edit each account’s display name and select which models it should offer. The legacy
Profile controls are available under 管理旧 Profile.
Resumes retain their recorded profile and account. Costs are estimates when available, not billing records.

### Legacy profile pools

Create profiles using model IDs from `offload profile models <profile> --json`.
Choose one profile per subscription pool. Offload never infers quota groups from model names.
For example, with profiles named `work`, `review` and `backup`:

```sh
offload default --caller codex --pool work review backup
offload default --caller codex --json
offload --caller codex --prefer review "Review the current changes"
```

Setting a single legacy Profile from the CLI replaces its pool.
The agent reads the ordered candidates and selects an available profile for the task.
Without a preference the primary goes first. On an explicit quota error before any
tool call, Offload tries each remaining available candidate once in configured order
within the original timeout. Each attempt gets its own history entry. Only the final
result goes to stdout. Exhaustion returns a nonzero exit and `quota_exhausted`.
A terminal AGY quota warning counts even when ACP ends normally, including a
third-party usage limit. A new invocation can try a replenished pool again.

For a new caller-routed task, an unavailable preferred candidate is skipped.
To allow a caller to use managed Codex accounts when its configured pool has no
usable candidates, open **Profiles → Caller defaults → Pool** or run
`offload default --caller codex --managed-codex-fallback on`. Use `off` to
revoke access. Clearing the mapping also revokes access. This opt-in includes
future managed Codex accounts with an enabled, usable profile. The CLI requires
a ready login and a fresh positive balance across all windows. It orders accounts
by remaining fraction, taking one profile per account and breaking ties by name.
System logins and third-party gateways are excluded from this extra selection.
The caller's JSON candidate list shows reserves only when needed.

A switch prints the original profile, actual profile and reason to stderr and
adds `profile_switches` to the JSON result and recent history. Plain stdout stays
the worker's report. Explicit profile or model pins, environment overrides,
resumes, threads and event-file runs keep their existing routing. A help request
exits successfully and creates no run. Older help-only errors are excluded from
statistics without editing the audit log.

### Profile status

Settings → Profiles opens a searchable overview. Select a row to see details,
check a connection or edit the profile. The editor retains caller defaults,
profile creation, and account settings. Filters separate failures, unchecked
profiles and disabled profiles.

Claude gateways show availability without a balance estimate. A successful CLI
run or manual check records `last_success_at` for that configuration. Existing
gateways start unchecked until a matching success is recorded. While enabled, the
app automatically checks available, enabled Claude gateways without a recorded
success on startup and when newly added profiles appear in polling. Once a success
is recorded, healthy gateways are skipped. Failures, including errors that cannot
be saved, retry at most once per gateway every 30 minutes during that app session;
unavailable profiles also retain the 30-minute recovery schedule. Automatic and
manual checks make a small real model request and may incur a charge. The manual
batch checks unavailable profiles only. Unchecked gateways remain eligible
after verified choices in an unpinned caller pool.

### 模型自动升级

在 Profile 编辑页选择固定版本、同系列最新版或官方推荐，策略立即保存。已绑定托管账号的现有和新增 Profile 默认跟随同系列，显式固定的设置优先。系统登录和第三方代理默认固定。

App 在启动时检查到期项，每六小时检查一次，账号登录成功后也会检查对应 Profile。总开关关闭、账号停用或 Profile 不可用时跳过。同一批次按账号共用动态模型目录。自动升级仅接受明确带版本号且系列前后缀一致的稳定模型，按数字比较版本。官方推荐仅采用后端明确提供的默认项。目录不明确时保留现状。检查新版本会用原配置发出最小真实请求，可能计费。

新任务使用验证后的版本，续接有记录的会话沿用原模型。模型权限、模型不存在或不兼容参数导致的新任务失败会触发后续任务回退，不重放失败任务。额度耗尽沿用原路由。历史菜单保留最近 15 次变动，回退后暂停该版本。

```sh
offload profile upgrade --due
offload profile upgrade NAME family
offload profile upgrade NAME recommended
offload profile upgrade NAME fixed
offload profile upgrade NAME
offload profile upgrade NAME rollback
```

### Subscription usage

For an AGY profile, click the quota badge in Settings → Profiles to see the
group, remaining percentage and local reset time for each window, the last
update, and a Refresh button. The app checks for due updates about every 30 seconds. It starts renewing AGY
and Codex balances after four minutes and retries busy or failed reads on later
polls. Routing still treats data five minutes old as stale.
The Accounts page, Profiles list and profile menu show the
last successful remaining percentage with its local update time, such as
`68% remaining · 10:12 updated`. The date is added when the update was not
today. A cached value is shown the same way as a fresh one, without a stale or
refresh warning. A cached 0% stays 0%, and a profile with no value shows
unknown. The observation banner still reports confirmed exhaustion and login issues.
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
  Unbound profiles use the local AGY login and share one private cache at
  `$XDG_CONFIG_HOME/offload/agy-quota.json` (default `~/.config/offload/`).
  Refresh after changing the native login.

Explicit `-p`, `-m`, `OFFLOAD_PROFILE`, resumes, named threads and exclusive events
files pin a single attempt. After tool use, inspect partial work before continuing.
A confirmed managed account sign-in failure may also skip to another configured candidate before any tool use. Generic rate limits do not trigger a switch.

**Execution scope:** default-policy Codex workers bypass approvals and sandboxing.
`-w` communicates write intent; it does not enforce a filesystem boundary. Give
workers a clear task and authorization scope. See [permissions](docs/guide.md#permissions).

## 账号管理

在设置 → 账号中添加 Codex、Claude 或 AGY 账号，完成官方 CLI 的浏览器授权后，在 Profiles 选择关联账号。名称由 1 至 32 个小写字母、数字和短横线组成，首位不能是短横线。相同平台下的账号名称是稳定标识，可以绑定多个模型。保留空选择即可沿用系统登录。第三方代理仍在 Profiles 管理，支持用 `token_cmd` 从本机钥匙串获取凭证。

```sh
offload accounts list --json
offload accounts login agy work
offload accounts login claude work
offload accounts login codex personal
offload accounts check agy work
offload accounts disable claude work
offload accounts enable claude work
offload accounts sync --json
```

账号页在同一个 AGY 登录下按服务商返回的额度组与窗口标识合并显示，悬停可查看共享该池的 Profile。账号页、Profile 状态和菜单显示最近一次成功读取的剩余额度及本地更新时间，例如「68% 剩余 · 10:12 更新」，不在今天更新时会带日期。缓存值与实时值同样展示，不再出现「额度待刷新」或「额度过期」；缓存的 0% 照常显示，没有数值时显示「额度未知」，观察页保留已确认的额度耗尽和登录异常提醒。未绑定账号的 AGY 配置归入系统账号。停用托管账号会阻止关联 Profile 执行和设为默认，重新启用会保留各 Profile 原来的停用设置。

展开托管账号，选择「删除账号及关联 Profile…」并核对清单。确认后会删除本机托管目录、关联的全部 Profile 和别名，保留系统登录、外部链接目标及历史记录。请先移除默认、候选及定时任务引用，并等待运行或排队任务结束。CLI 使用 `offload accounts delete <backend> <name> --profiles-json '["p1","p2"]'`，清单须与 `accounts list --json` 返回的关联名称完全一致，无关联时传 `[]`。

修改已有 Profile 时只提交需要变更的字段。Claude 官方账号要求 `auth_mode` 为 `native`。用空字符串解除绑定。修改绑定后，已有 Claude 和 AGY 会话要求恢复原绑定才能续接。

```sh
echo '{"name":"existing-agy","account":"work"}' | offload profile save --json
echo '{"name":"existing-claude","auth_mode":"native","account":"work"}' | offload profile save --json
echo '{"name":"existing-codex","codex_account":"personal"}' | offload profile save --json
```

- 新账号使用本机 Offload 配置目录中的 `<backend>-accounts/<name>`。Codex 使用独立 `CODEX_HOME` 和权限 0600 的 OAuth 文件，Claude 使用独立 `CLAUDE_CONFIG_DIR`，AGY 使用独立 HOME 和 XDG 目录。原生凭证由各 CLI 管理。账号环境隔离不提供文件系统沙箱。
- 旧 Codex 链接只在用户明确选择迁移时替换。新授权在临时目录完成，原凭证可读时核对账号 ID，成功后原子替换本地链接。断链无法核对原身份，务必选回原账号。不会删除外部文件。重新授权 Claude 或 AGY 时也请选回原账号。
- App 开启时约每 30 秒检查一次是否需要更新。Codex 和 AGY 额度满 4 分钟开始刷新，账号忙或读取失败时保留上次结果并在后续轮询重试。路由仍按 5 分钟判断数据是否新鲜。Codex 通过官方 app-server 获取额度，遇到认证拒绝时尝试一次刷新。AGY 按账号缓存动态模型和额度池。Claude 使用官方登录状态和调用时的原生续期，不估算余额。未检测、网络异常和余额为零分别处理。
- 明确的登录失效会暂停关联 Profile。进入账号管理点击重新登录，按服务商要求完成授权。后台不会自动打开浏览器，停用或外部链接账号不自动续期。账号使用中无法同时迁移。只在已配置候选集合内、无工具调用且可安全重试时，认证失败才允许切换。手动指定和续接任务保持原绑定。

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
The main agent handles quick, well-scoped checks it can verify with isolated
tests. Delegate work with defined scope and stopping conditions when it is
expected to shorten the critical path to verified acceptance.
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

macOS App 运行期间会自动串行检测 profile：启动及轮询发现新增配置时，会检测已启用、可用且没有 `last_success_at` 成功记录的 Claude 代理；成功后只要仍可用便不再重复检测。失效项至少等待 30 分钟才复测，此后每项至少间隔 30 分钟；未能落盘的检测异常也会在本次 App 运行期间限频 30 分钟。自动检测会发起最小真实模型调用，可能计费。关闭设置窗口不影响检测；没有待检测代理或到期失效项时不会发起模型调用。**Offload 总开关关闭时（设置 > Offload，或 `offload disable`）自动检测和手动 Check profile 都不会启动，也不会产生模型调用；重新开启后恢复。**停用的 profile 或账号不会自动检测。仅关闭设置窗口、退出界面或停用 Agent 技能都不能代替总开关。设置中的 **Check profile** 可检查任意 profile，**Check all unavailable** 仍只立即检查失效项（会产生最小真实模型调用），并显示进度及取消按钮；取消不会由 App 改写可用状态。
