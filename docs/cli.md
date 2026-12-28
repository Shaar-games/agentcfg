# Command-line interface and initial setup

`agentcfg` without arguments (or `agentcfg help`) prints command help without
editing configuration. All canonical sources live under `~/.agentcfg/`.
The interactive configuration entry point is `agentcfg config`. If the canonical
settings and MCP files are missing, it offers to run initialization first.
Declining or cancelling that prompt writes nothing. If an older setup is only
partial and has never synchronized native files, the prompt offers to archive
its existing sources before initialization; it never merges or overwrites them.

## Direct configuration commands

The singular and plural forms are aliases. Each launches its section of the
same Huh interface:

| Commands | Operation | Read-only form |
| --- | --- | --- |
| `agentcfg harness`, `agentcfg harnesses` | Choose enabled user-level harnesses | `agentcfg harness --plain` |
| `agentcfg skill`, `agentcfg skills` | Choose which configured harnesses receive each skill | `agentcfg skills --plain` |
| `agentcfg mcp`, `agentcfg mcps` | Choose per-harness MCP availability and shared/isolated operation | `agentcfg mcps --plain` |
| `agentcfg config` | Open the compact configuration menu | Use the relevant category's `--plain` form |

Configuration and `agentcfg list` share the same six overview entries:
**Harnesses**, **MCP servers**, **Skills**, **Agent Plugins**, **Refresh** and
**Exit**. The four categories show aligned numeric counts; Harnesses counts
the currently enabled harnesses. Refresh reloads the inventory without writing
configuration. Skill rows show enabled-harness counts; plugin rows show
MCP / skill counts, with warnings retained for invalid plugins. The overview
also reports how many MCP servers need a login. MCP rows and details show local
authentication status and the relevant login command.

Diagnostics and synchronization are not overview menu entries. Use
`agentcfg status`, `agentcfg validate` and `agentcfg sync` for those operations.

**All Huh navigation and action menus are Select fields.** Move with ↑/↓ and
press **Enter** to open the highlighted section, select an MCP or skill, or
confirm an action (including shared/isolated). No Space key is needed for a
single selection. **Only availability involving multiple harnesses, MCPs or
skills uses MultiSelect checkboxes**: Space checks/unchecks, Enter saves, and
Ctrl+C cancels. Current availability selections are prechecked. The interface
edits canonical settings; native harness files change only after an explicit
sync confirmation.

Menus show up to **ten option rows** before native Huh scrolling. Short lists
stay fully visible, and checkbox menus open at the first option while retaining
all prechecked values. Titles and wrapped descriptions have their own space.
**Back** (or **Exit** in the main menu) stays pinned below the scrollable options,
including while filtering. It occupies the tenth option row, leaving nine rows
for content. Short lists fill the gap with visual space. Arrow keys skip that space directly;
it adds no selectable entries or numbered accessible choices.
The empty space shrinks on smaller terminals so it does not cause scrolling.
Press Tab to focus the pinned action directly, including from a filter, then
Enter to activate it. Outside a filter, Esc also focuses that action.
The Harnesses checkbox screen also has a separate **Back** action: move below
the last checkbox or press Esc/Tab to focus it, then Enter to discard pending
changes and return. Enter on a checkbox still reviews the selection. Accessible
numbered mode accepts `b` followed by Enter to return without saving.
Long review notes also use a viewport of at most ten rows. Smaller terminals reduce that viewport while preserving native
scrolling and every selection. Only a terminal too small for even one content
row plus its help falls back to Huh's complete accessible list. Set `AGENTCFG_ACCESSIBLE=1` to request that mode explicitly.

Status columns align by terminal cell width, including wide Unicode labels.
Colors distinguish actions, information and warnings; `NO_COLOR` or
`CLICOLOR=0` disables navigation colors. Huh's footer supplies keyboard help.

`--plain` on a category command prints its effective settings without opening
Huh, editing sources or starting MCP processes. It is useful in scripts:

```sh
agentcfg harnesses --plain
agentcfg skill --plain
agentcfg mcps --plain
agentcfg list --plain
agentcfg validate --plain
agentcfg sync --plain         # Read-only preview of native changes
agentcfg status --json        # Machine-readable broker state
```

`--plain` controls presentation on supported commands. It does not implicitly
approve a write: `sync --apply` and any confirmation bypass such as `--yes`
are separate, explicit operations. `agentcfg config` is the interactive menu,
so use an individual category with `--plain` in a noninteractive workflow.

## `agentcfg init`: import and migrate

`agentcfg init` reads the supported user-level MCP definitions and skills,
asks which AI harnesses to enable, then requests one confirmation. Approval
imports the complete portable inventory into `~/.agentcfg/`, replaces the
selected harnesses' MCP entries with `agentcfg connect` broker proxies, and
copies the canonical skills into those harnesses' own directories.

Native MCP provenance does not restrict availability: every imported MCP is
available to all selected harnesses. Explicit skill `metadata.harness` filters
remain effective. Imported skills are removed from their old native locations,
including shared/legacy roots and unselected harnesses; selected destinations
are recreated as physical copies. Neither MCP processes nor skills are executed
during initialization. Unrelated native settings are preserved.

```sh
agentcfg init --plain                     # Read-only discovery and full details
agentcfg init                            # Choose harnesses and confirm once
agentcfg init --harnesses codex,cursor     # Set the destination selection
agentcfg init --harnesses codex,cursor --yes # Approve the complete migration
```

`--yes` authorizes both canonical creation and native migration. There is no
optional synchronization step after successful initialization. JSON/JSONC and
Codex TOML MCP entries are adopted only with revalidated scanner proofs.
Original files and skill directories are backed up for `agentcfg restore`.

The app-owned Codex desktop `node_repl` service keeps its native configuration
and private session pipes. It is listed under `Kept native` in `init --plain`,
rather than being treated as a failed user MCP import. Ordinary user MCPs named
`node_repl` are not excluded. Unsupported options are reported by MCP name and
option name, without printing their values.

Init preserves an explicitly configured `cwd` and does not add the home directory
when it is absent. Without an explicit `cwd`, a stdio MCP uses the connecting
harness's working directory. Sharing applies to clients with the same effective
working directory. This version uses broker IPC v4. After upgrading from an
older broker protocol, run `agentcfg stop`, then reconnect the MCP clients so
the new broker starts. Status and stop remain compatible with the older broker.

Unsupported active MCP definitions, unreadable/nonportable skills and ambiguous
names block initialization before canonical publication; `init --plain` shows
the source details. Init must not report success with a partial inventory.
A later migration failure attempts to restore the native baseline and archives
the imported canonical sources, so a failed attempt can be reviewed and retried.

After success, only `~/.agentcfg/` supplies upstream definitions and skill
content. Use `agentcfg config` to edit availability, then `agentcfg sync --plain`
and `agentcfg sync --apply` for subsequent changes. Skills are copied by default;
`sync --skill-mode auto` or `symlink` remains an explicit alternative. Native
manual edits remain conflicts, rather than being silently overwritten.

For an earlier canonical-only initialization, run `agentcfg restore` before
initializing again. Restoration preserves the old canonical data in an archive.

## OAuth login and connection policy

The default is an explicit login before using an HTTP MCP that requires OAuth:

```sh
agentcfg auth login <name>
agentcfg auth login <name> --no-browser   # Open the displayed URL yourself
agentcfg auth status <name> --json
agentcfg auth logout <name>
```

Use the canonical name shown by `agentcfg list`. A URL-only HTTP definition can
discover OAuth and register a client when the provider supports it; no `oauth`
block needs to be added to `mcp.json`. Providers requiring a preregistered client
use the [per-server OAuth settings](configuration.md#oauth-for-http-mcp-servers).
Login stores the grant encrypted and verifies MCP initialization. If
initialization is public and an individual tool asks for OAuth, run the login
command shown in that tool's error, then retry the tool yourself. Reconnect a
client that stopped after a login-required error. Logout deletes the local grant;
it does not revoke the provider's tokens.

Automatic browser login is an opt-in for `connect`:

```sh
agentcfg connect --server <name> --auto-auth
agentcfg connect --server <name> --auto-auth=false
```

An explicit flag wins over `oauth.autoOpenBrowser` in
`~/.agentcfg/agentcfg.json`, whose default is `false`. Setting it to `true`
enables browser login for connections without an explicit flag, including the
stdio proxies generated for harnesses. `--auto-auth=false` keeps one connection
manual even when that global setting is enabled.

With automatic login enabled, a required authorization opens the browser and
keeps initialization pending until consent, token storage and the real upstream
initialization complete. Existing credentials and refresh tokens are reused.
The wait remains bounded by agentcfg's request deadlines and the MCP client's
own startup/request timeout. If the client stops waiting, use `auth login`
first and reconnect. Automatic login requires an available loopback HTTP callback;
custom callbacks that need pasted input use the manual command.

The MCP connection stays on stdio through the private broker connection. Browser
messages go to stderr, and the temporary OAuth callback closes when sign-in ends.
An interrupted tool operation is not automatically replayed after a new login.

### Local authentication status

`list`, `mcps`, `status`, `auth status` and the TUI show local authentication
state. `validate` and `sync` also surface login and credential-storage notices;
authentication does not replace their configuration and synchronization checks.
`status --json` and `auth status --json` include an `authentication` field.

| State | Meaning |
| --- | --- |
| `login required` | Local evidence shows that a new login is needed; the command is displayed. |
| `credentials saved` | An unexpired access token is stored; the server has not been contacted to verify it. |
| `refresh available` | A stored refresh token can be tried on the next connection. |
| `auth unknown` | No OAuth requirement has been recorded for this URL-only server. |
| `credential store unavailable` / `credential status unavailable` | The local cache cannot be inspected; this does not establish that a public MCP requires login. |

These inspections do not start an MCP, open a browser, refresh credentials or
contact a provider. An ordinary access-denied response remains distinct from a
request for login or additional scopes. Tokens and provider callback URLs are
not included in these status fields.

## Provenance, duplicates and MCP checks

`explain` and `duplicates` read user-level configuration and installation
evidence. Neither command starts an MCP or edits harness files. The native
plugin scan includes explicitly enabled Codex plugins with a single cached
version and Claude Code user installations with a separate MCP file. Dynamic
providers and ambiguous caches may be absent from the results.

```sh
agentcfg explain skill swarm
agentcfg explain mcp context-mode --harness opencode
agentcfg duplicates
agentcfg duplicates --skills
agentcfg duplicates --mcp
agentcfg test chrome-devtools
agentcfg test --all
agentcfg test --network gitlab
agentcfg test --all --network
```

`explain` prints the canonical or plugin source, the plugin version when the
manifest loaded, and whether each enabled harness receives the item. Environment
values, headers and OAuth material are omitted. `duplicates` recommends a
single source, prints a bounded diff when same-named skills differ, and never
deletes a file. `--apply` is rejected. `test` reports configuration, executable,
startup, transport, local authentication, initialization, `tools/list` and
cleanup separately. Each stdio test launches the configured command, which
can itself access the network. Only test commands you trust. Streamable HTTP
tests skip connection steps unless you pass `--network`. That option uses
the configured transport, including headers and stored credentials. A test
requests the tool list and closes the transport without invoking a tool.

## Diagnosis, plugins, and selective sync

`agentcfg doctor` reads local configuration, plugin manifests, the sync plan,
broker status, and stored authentication. It does not modify configuration and
does not contact MCP endpoints. A healthy local result describes local checks
only. `doctor network` compares the terminal and broker proxy settings, reports
certificate bundle settings and resolves each HTTP route locally. Adding
`--server NAME` sends one GET to the configured endpoint without its query,
URL user information, configured headers or OAuth credentials. The probe
does not follow redirects. An endpoint can reject GET while accepting MCP POST.

`doctor --report`, `doctor --json` and `export --redacted` omit command
arguments, environment and header values, raw parser errors, URL paths and
queries. Reports still identify servers, plugins, hosts and variable names.
Review those identifiers before sharing outside your organization.

```sh
agentcfg doctor
agentcfg doctor --server chrome-devtools
agentcfg doctor --harness codex
agentcfg doctor --report
agentcfg doctor --json
agentcfg doctor network
agentcfg doctor network --server infinite
agentcfg export --redacted
```

`plugin install` clones a Git repository from HTTPS, SSH (`git@host:path`)
or a local repository. Use Git's credential manager for private repositories.
`--ref` selects a branch, tag or commit. Updates validate the candidate in
a temporary checkout before activating it. Local edits block replacement or
removal of a managed clone. `plugin link` accepts a directory with a valid
`plugin.json`, including a non-Git directory. It creates a Windows junction
or a POSIX symlink. Editing the source changes the linked plugin immediately.

Provenance is stored in `~/.agentcfg/plugin-sources.json`. Uninstall removes
the managed checkout or link and preserves an external link target. Run
`sync` to preview the effect on clients. Hooks remain disabled.

```sh
agentcfg plugin install https://github.com/example/plugin.git --ref v1.2.3
agentcfg plugin link .
agentcfg plugin list
agentcfg plugin inspect mdw-team-kit
agentcfg duplicates --skills
agentcfg plugin migrate mdw-team-kit
agentcfg plugin update mdw-team-kit
agentcfg plugin uninstall mdw-team-kit
```

Migration is optional. It moves identical standalone skill directories to
`~/.agentcfg/plugin-backups/`, leaving linked and differing copies untouched.
Use `agentcfg sync --apply` after reviewing the changes.

`sync --only`, `--plugin`, `--skill`, `--server`, and `--harness` leave every
unselected owned entry in place, including its ownership record. A plugin that
fails to load does not cause managed skills or MCP entries to be removed.

```sh
agentcfg sync --only mcp
agentcfg sync --only skills
agentcfg sync --only instructions
agentcfg sync --harness codex
agentcfg sync --plugin mdw-team-kit
agentcfg sync --plugin mdw-team-kit --skill swarm
agentcfg sync --skill swarm
agentcfg sync --server chrome-devtools
```

Preview is the default. Add `--apply` to write the selected changes. An edit
inside Codex's single managed TOML block blocks a rewrite of that block.
Legacy skill ownership records without a source ID are retained during
selective pruning until a full sync can refresh them.

`agentcfg restart <server>` and `agentcfg reload` talk to a broker that is
already running. Reload applies timeouts and clears retry delays.
`reload --changed` also closes processes whose definitions changed or were
removed. Restart closes the selected server's sessions. Affected clients must
reconnect, which starts a fresh process on demand. No pending tool is replayed.

`status --json` includes process age information, client counts by harness,
initialization and protocol details, restart counts, startup averages and
configuration freshness. `logs` reads the running broker's last 512 events
from memory. Only broker-defined messages are recorded. The history and error
counts reset when the broker exits. Filters can be combined.

```sh
agentcfg logs --server chrome-devtools --errors --since 1h
agentcfg logs --follow
agentcfg restart chrome-devtools
agentcfg reload --changed
```

## Shell completion

`agentcfg completion <shell>` prints a completion script for Bash, Zsh, Fish,
PowerShell 5.1, or PowerShell 7. The accepted shell IDs are `bash`, `zsh`,
`fish`, `powershell` and `pwsh`; the last two generate the same script.
See [completion.md](completion.md) for commands to load it now or install it
persistently.

## Other useful commands

`agentcfg status` inspects the broker without starting it;
`agentcfg stop` stops a running broker. `agentcfg update` updates the
executable, while `agentcfg version` prints the current version.

See the [canonical configuration](configuration.md) and
[synchronization safety](synchronization.md) references for data formats,
ownership tracking and conflict handling.

## `agentcfg restore`: return to the pre-init state

```sh
agentcfg restore --plain  # Read-only recovery preview
agentcfg restore          # Review and confirm in an interactive terminal
agentcfg restore --yes    # Explicitly approve recovery without prompts
```

New initialization writes a recovery marker alongside the canonical files.
The first native synchronization captures the files and skill trees it is
about to replace, before changing any native destination. Restoration reuses
sync's preimage checks, backups and rollback. It restores existing native MCP
configuration byte-for-byte, restores original skill directories, and removes
native destinations created by that initial synchronization.

The entire `~/.agentcfg/` directory, including later canonical edits, original
backups and recovery data, moves to `~/.agentcfg-restored-<timestamp>/`.
No canonical content is deleted. After recovery, `agentcfg init` can run again.
Native files must still match their recorded initialization output (or already
be back at their original state). A manual native edit or a later sync that
changed that output blocks recovery before any native write; it is never
silently overwritten.

A partial or canonical-only setup made by an older version can also be
archived if there is no native sync manifest or backup history. Older setups
that have already synchronized native files but have no recovery marker are
refused: the command cannot prove their pre-init state. Their existing backups
remain in `~/.agentcfg/backups/` for deliberate manual recovery.
