# Configuration and portable plugins

`config.Load(root)` reads canonical sources under `<root>/.agentcfg/`. The public CLI uses the user's home directory as `root` and synchronizes definitions through native harness configuration adapters. Loading returns resolved servers, discovered skills, settings and warnings without executing processes, looking up executables, contacting networks, creating directories or writing harness configuration.

## Sources

| Location relative to root | Purpose |
| --- | --- |
| `.agentcfg/mcp.json` | Explicit canonical MCP servers and optional agentcfg fields |
| `.agentcfg/agentcfg.json` | Selected harnesses, runtime durations, OAuth interaction policy and named overrides |
| `.agentcfg/skills/<skill>/SKILL.md` | Standalone skills |
| `.agentcfg/plugins/<folder>/plugin.json` | Required portable plugin manifest |
| `.agentcfg/plugins/<folder>/mcp.json` | Optional portable MCP component |
| `.agentcfg/plugins/<folder>/skills/<skill>/SKILL.md` | Optional portable skills |

Only immediate plugin directories and immediate skill directories are discovered. The manifest name, rather than the installation folder name, supplies a plugin's namespace. Missing optional sources are valid. The source root itself must exist and be a directory.

`agentcfg` without arguments displays help. `agentcfg config` opens the Huh
configuration interface. **Navigation and action choices use Huh Select**
(↑/↓ to navigate, **Enter to validate**). **Only multi-value availability**
for harnesses, MCPs and skills uses MultiSelect checkboxes (Space to toggle,
Enter to save, Ctrl+C to cancel). The direct section commands are
`agentcfg harness` / `harnesses`, `agentcfg skill` / `skills` and
`agentcfg mcp` / `mcps`; both spellings in each pair have the same meaning.
Each accepts `--plain` to display effective configuration without writing.
See [CLI usage](cli.md) for commands and [completion](completion.md) for Bash,
Zsh, Fish and PowerShell setup.

### Initial discovery

`agentcfg init` discovers supported, user-level native MCP entries and skill
directories from installed harnesses. On an interactive terminal, it uses
Huh Select for navigation/actions and checkboxes only for multi-availability
choices, previews the proposal, and requests confirmation **before creating
canonical sources**. It does not execute discovered MCPs or skills.
`agentcfg init --plain` produces only a read-only discovery preview.

Credentials in environment variables, arguments, URLs and headers are copied
unchanged into `~/.agentcfg/mcp.json`. Yellow warnings are informational and do
not block initialization or add a confirmation. Variable expressions are also
copied literally; agentcfg does not evaluate harness-specific substitutions.
Invalid definitions and unsupported options still require correction rather
than silently losing configuration.
Client-side timing settings (`timeout` in OpenCode/Gemini and
`startup_timeout_sec`, `startup_timeout_ms`, `tool_timeout_sec` in Codex) are
omitted with a nonblocking warning. Agentcfg's runtime deadlines apply after
import; the original native values remain in the initialization restore point.

A single confirmation approves the complete initialization: canonical import,
broker proxies in selected harnesses, and physical skill copies. `init --yes`
explicitly approves the same migration without prompts; `init --plain` remains
read-only. There is no successful canonical-only init mode.

Identical definitions with the same MCP name are imported once, across harnesses
and across multiple files of the same harness. Different definitions sharing a
name are preserved separately, with a harness suffix and a definition hash when
needed; a warning reports the names. Initialization synchronizes all existing
OpenCode user JSON/JSONC locations, including legacy locations, and subsequent
syncs track each file. Restore recovers each original file byte for byte.

Imported MCPs are available to the globally selected harnesses by default;
their former location is provenance, not an availability filter. Native disable
flags become canonical availability filters: a fully disabled MCP stays disabled,
and a copy disabled only in one harness is not enabled there. If a harness has
both active and inactive copies of the same definition, its active copy wins.
Disable-only overrides, including disabled-server lists without an MCP section,
are retired when a complete definition was also imported.
Only imported names are removed from native disabled-server lists; unrelated
policies remain unchanged.

All portable native skills are centralized, including skills from unselected harnesses, and copied
according to their explicit `metadata.harness` filters. Their original locations
are backed up and retired. JSON/JSONC and Codex TOML adoption preserve unrelated
native settings. Incomplete imports and concurrent edits block initialization;
a failed migration attempts to restore the native baseline and archives its
canonical imports for review. `agentcfg restore` reverses a completed init.
Subsequent managed synchronizations update the expected generated state while
keeping the original restore baseline. This includes adding or removing MCPs,
changing skills and enabling another harness. Failed writes roll back their
restore checkpoint and newly created empty native directories. Unrelated manual
native edits remain protected: synchronization preserves them, and restore
refuses to overwrite a native file that diverged from its recorded state.


The Windows Codex desktop `node_repl` runtime is preserved in its native config
when its bundled executable and private session-pipe configuration identify it.
It remains managed by Codex, does not block user MCP imports, and is not copied
to other harnesses. A custom MCP merely named `node_repl` is still imported.
`init --plain` lists preserved runtimes separately from import failures.

The configuration loader itself remains read-only. Initialization is an
explicit CLI operation that reads supported installed harness locations and
asks before writing; it does not change the semantics of `config.Load`.

## Canonical MCP servers

~~~json
{
  "mcpServers": {
    "local-tools": {
      "type": "stdio",
      "command": "node",
      "args": ["./tools/server.mjs"],
      "env": {"LOG_LEVEL": "info"},
      "harnesses": ["claude-code", "codex"],
      "sharing": "shared"
    },
    "documentation": {
      "type": "streamable-http",
      "url": "https://example.com/mcp",
      "sharing": "isolated"
    }
  }
}
~~~

The root object accepts `mcpServers` and an optional `$schema`. If present, the schema identifier must be the supported MCP identifier shown below. Canonical server objects can add `harnesses` and `sharing`; those additions are agentcfg configuration, not part of the portable plugin schema.

| Transport | Required fields | Optional fields |
| --- | --- | --- |
| `stdio` | `command` | `args`, `env`, `cwd` |
| `streamable-http` | `url` | `headers`, canonical `oauth` settings |

An omitted canonical `type` is inferred from `command` or, if no command is supplied, `url`. A plugin must declare its type explicitly. Fields belonging to another transport and other unknown fields invalidate that entry. Legacy `sse` entries produce a warning and are skipped; this does not prohibit SSE responses belonging to Streamable HTTP.

`command` is an executable token and `args` is an array of separate strings. The loader does not construct a shell command. Bare executables are left for the launcher to resolve. Canonical path commands may be absolute or relative to the source root and must resolve to regular files. An omitted canonical `cwd` remains unset: the MCP inherits the connecting client's working directory. An explicit relative value resolves from the source root and must already be a directory. Shared stdio processes are grouped by their effective working directory; clients in different projects do not reuse the same process unless they configure a common explicit `cwd`. Machine-specific absolute paths are allowed in canonical configuration.

Environment names must be nonempty, contain neither NUL nor `=`, and be unique ignoring case. Argument and environment values cannot contain NUL bytes. These checks do not interpret arguments as filesystem paths.

## Harness selection and overrides

The default settings are:

~~~json
{
  "harnesses": ["claude-code", "codex", "cursor", "opencode", "gemini"],
  "runtime": {
    "idleTimeout": "5m",
    "requestTimeout": "5m"
  },
  "oauth": {
    "autoOpenBrowser": false
  },
  "serverOverrides": {}
}
~~~

`antigravity` is also accepted and targets `~/.gemini/config/mcp_config.json` and `~/.gemini/config/skills/`, the Google Antigravity personal layout. VS Code has no supported user-scope adapter: `agentcfg init --harnesses vscode` refuses this selection. Duplicate harness names are removed while retaining their order. Unknown names are errors.

Runtime durations use Go duration syntax, such as `30s` or `5m`, and must be positive. An omitted field retains its default.

`oauth.autoOpenBrowser` controls whether `agentcfg connect` may open a browser
when an upstream HTTP MCP needs OAuth. It defaults to `false`;
`agentcfg auth login <name>` is the normal manual workflow. An explicit `connect --auto-auth` or
`connect --auto-auth=false` overrides the setting for that connection. This
global interaction setting is separate from a server's OAuth client definition.

The global `harnesses` list selects sync destinations. An explicit empty global list selects none. A server or skill filter narrows those destinations. An omitted filter allows all selected harnesses. For skills, `metadata.harness: none` represents an explicitly empty selection. Direct CLI connections with no harness name are allowed by `config.Allows`; these filters are routing preferences, not authorization controls.

Use fully qualified plugin IDs in overrides:

~~~json
{
  "harnesses": ["claude-code", "codex", "antigravity"],
  "serverOverrides": {
    "docs-helper.context7": {
      "harnesses": ["codex", "claude-code"],
      "sharing": "isolated"
    }
  }
}
~~~

Server overrides replace only fields explicitly present. For example, `"harnesses": []` clears a narrower filter. `sharing` accepts exactly `shared` or `isolated`; an empty string is invalid. Skills use `metadata.harness` in their own SKILL.md, not settings overrides.

Use the optional `proxy` map in a server override to set `HTTP_PROXY`,
`HTTPS_PROXY` or `NO_PROXY` for one server. This keeps local network policy
out of portable plugin files. For example, the following configuration routes
HTTPS requests for `infinite` through a proxy except for internal hosts.

~~~json
{
  "serverOverrides": {
    "infinite": {
      "proxy": {
        "HTTPS_PROXY": "http://proxy.example.org:8080",
        "NO_PROXY": "localhost,.internal.example.org,10.0.0.0/8"
      }
    }
  }
}
~~~

Streamable HTTP uses Go's proxy rules. Omitted values inherit the process
environment and an empty value clears that setting. Stdio commands receive
these variables in their environment and apply their own network policy.
OAuth discovery and token exchanges keep their separate transport policy.
Use `agentcfg doctor network` to compare the detached broker and current
shell. Restart the broker to pick up a changed shell environment.

`shared` is the server default and requests a shared upstream instance. `isolated` requests a separate upstream connection for each client. Choose the latter when an MCP relies on private session state or client callbacks; see the runtime documentation for the supported shared-session operations.

Skills are distributed into each selected harness's own directory; Codex uses `~/.codex/skills/` (its [supported legacy user location](https://github.com/openai/codex/blob/main/codex-rs/ext/skills/src/host_roots.rs)), rather than the shared `~/.agents/skills/`. During initialization, imported skills from every native location are backed up and removed after their canonical copies have been verified; enabled destinations are replaced with physical copies. Existing agentcfg-managed shared skills migrate on the next sync. Unimported skills and manually modified managed entries are protected. `agentcfg restore` restores the original shared imports when an initialization restore point exists.

Initialization follows existing user-declared symlinks and Windows junctions,
including shared skills roots, individual skills, nested assets, MCP files and
linked harness directories. Targets may be elsewhere on disk; only the declared
user harness locations are discovered, never project configurations. Sources are
snapshotted before any shared alias is detached. Imported content becomes
physical canonical copies, then physical copies or broker entries in the selected
harnesses. Independent external targets remain unchanged.

`agentcfg restore` restores the original entries, including relative links and
junction types, by moving the saved entries back. Unrelated files in a linked
harness directory are preserved. A changed source, changed backup or manual edit
blocks replacement. Broken links, cycles, special files and trees exceeding the
snapshot limits produce an error before their native entries are replaced.
Layout staging stays in the private `~/.agentcfg/restore/layout/` directory,
outside native skill discovery. Windows rename sharing/access conflicts are
retried for up to five seconds, with identity, content and ownership checks
repeated before retrying. Cancellation returns through rollback; persistent locks
or permission errors leave the originals and recovery data intact. No permissions
are elevated or protections disabled. Older restore journals with sibling staging
paths remain readable.

Native layout snapshots are bounded to 100,000 entries, 512 MiB total and 64 MiB
per file; the smaller skill discovery limits still apply to imported skills.

The canonical sources remain under `~/.agentcfg/skills/`. Harness-native discovery can still read additional locations independently of agentcfg; distribution filters are not an isolation or authorization boundary.

## Portable manifests

A minimal `plugin.json` is:

~~~json
{
  "$schema": "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
  "name": "docs-helper"
}
~~~

The required name uses 1–64 ASCII lowercase letters, numbers, dots or hyphens, begins and ends with an alphanumeric character, and contains neither `--` nor `..`. Optional metadata fields are `version`, `description`, `author`, `homepage`, `repository`, `license`, `keywords` and `extensions`. `displayName` is accepted on schema 1.0.0 and 1.1.0.

Schema `https://agent-plugins.org/schemas/1.1.0/plugin.schema.json` is also
accepted. The CLI discovers the fixed asset `assets/icon.png`. It displays
`privacyPolicyUrl` and `termsOfServiceUrl` in `plugin inspect` without fetching
them. The 1.1 loader confines component paths to the plugin root. Version
1.0 keeps support for existing explicitly linked sources.

For version 1.1, the loader checks the root `hooks.json` against the portable
hooks format and reports recognized events such as `SessionStart`. Support
is limited to inspection. AgentCFG never executes handlers or installs them
in a client. Unknown fields and unsupported events produce diagnostics.
If a manifest or managed component fails to load, sync preserves existing
managed entries and ownership until the source can be read again.

Metadata is checked by its specified JSON type. Version, URL, email and license strings are not rejected for lacking a particular external format. An author object permits only string fields `name`, `email` and `url`; keywords must be strings.

The author schema is closed, but the normative client rules specify two recovery cases: **report and ignore unknown top-level manifest fields**, and **report and ignore non-object extensions**. Other manifest violations reject that plugin. agentcfg does not implement extension namespaces, so their values are ignored without assigning semantics. Unknown manifest fields never override the fixed component locations. These recovery rules follow [loading and discovery](https://agent-plugins.org/client-implementers/loading-and-discovery) and [specification §§5.2 and 8.1](https://agent-plugins.org/specification).

## Portable MCP components

~~~json
{
  "$schema": "https://agent-plugins.org/schemas/1.0.0/mcp.schema.json",
  "mcpServers": {
    "context7": {
      "type": "streamable-http",
      "url": "https://mcp.context7.com/mcp"
    }
  }
}
~~~

Both `$schema` and `mcpServers` are required, and no other top-level fields are permitted. Each server uses the closed portable transport variant. Thus `harnesses`, `sharing`, `disabled` and inline client options invalidate a portable server entry; put agentcfg preferences in the external overrides file.

For this example the resolved identifier is `docs-helper.context7`. A plugin's skill `documentation-check` becomes `docs-helper.documentation-check` internally. Its original skill name and source frontmatter remain unchanged.

agentcfg recognizes Agent Plugins 1.0.0 and 1.1.0 locally. The MCP schema
version must match the manifest. No schema is fetched while loading.
Unsupported or mismatched identifiers disable the affected plugin or component.

## Plugin paths and variables

Canonical directories, plugin catalogs, packages and their read-only components may use explicit symlinks or Windows junctions, including external targets. Manifest, MCP, command, working-directory and skill paths must remain lexically inside their declared package; existing links are resolved for reading. Synchronization copies skill contents into physical destination trees. Writable plugin data retains its dedicated containment checks.

On Windows, the shared path resolver obtains the final path through a metadata handle and [GetFinalPathNameByHandle](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-getfinalpathnamebyhandlew). This also resolves directory junctions that the standard Go path helper can leave at their apparent location.

For plugin stdio servers:

| Field | Interpretation |
| --- | --- |
| `command` | Bare executable name, or a package path beginning `./` |
| omitted `cwd` | Resolved plugin root |
| `cwd: "./work"` | Existing directory inside the plugin |
| `cwd: "${PLUGIN_ROOT}/work"` | Existing directory inside the plugin |
| `cwd: "${PLUGIN_DATA}"` or a child | Dedicated data directory; may be absent during load |
| `args` and environment values | Opaque strings with the two supported substitutions |

Portable paths use forward slashes; explicit backslashes and drive/stream colons in package-relative fields are rejected. Traversal outside the declared package invalidates that entry; an explicit existing link may refer to an external read target. A package command must resolve to a regular file.

`${PLUGIN_ROOT}` and `${PLUGIN_DATA}` are replaced textually, in one non-recursive pass, in arguments, environment values and working directories. Unknown placeholders stay literal. Replacement never applies to commands, environment keys, URLs or headers, and does not expand arbitrary host environment variables.

The launcher receives reserved `PLUGIN_ROOT` and `PLUGIN_DATA` environment variables. Plugin-defined replacements, including case variants, are rejected. Data is assigned to:

~~~text
<user-home>/.agentcfg/data/plugins/<manifest-name>
~~~

That location remains stable across updates using the same manifest name. Existing data paths must be directories, remain within the source root, and must not alias another plugin's data directory. The loader computes missing paths without creating them. The process launcher is responsible for creating the data directory and a selected data-rooted working directory immediately before launch.

Lexical path checks reject package traversal during this load. They do not sandbox a subprocess or freeze a filesystem against later changes. Arguments and environment values remain opaque even when they look like paths.

## Remote URLs and headers

URLs must be absolute HTTP(S), have a valid host/port, and contain no fragment. Literal URL credentials and HTTP endpoints are accepted; native import warns without blocking. IPv6 literals use brackets. Empty/invalid ports, malformed authorities and unsupported URL schemes invalidate only their entry. OAuth issuer, metadata and callback URLs retain their separate validation requirements.

Headers are literal string maps with valid HTTP names and values. Duplicate names ignoring case and control-character injection are rejected. Portable headers are visible package data and should not contain credentials. Agent Plugins 1.0.0 defines no portable OAuth or credential-reference fields; the loader does not perform authentication. See the [MCP component specification](https://agent-plugins.org/plugin-authors/mcp-servers).

## OAuth for HTTP MCP servers

An HTTPS MCP entry with just `url` can use OAuth discovery when authentication
is required. Loopback HTTP is also supported for local endpoints. Agentcfg
derives a stable temporary callback address and uses dynamic client registration
when supported by the provider. These defaults are applied at runtime; login,
connection and status commands do not add an `oauth` block to `mcp.json`.
Public URL-only MCPs continue to work without a credential store. Static authorization
headers and URL credentials keep their existing authentication configuration.

Use `agentcfg auth login <name>` before connecting, or opt into browser login
with `connect --auto-auth` or the global setting above. The client-facing
transport remains stdio. See [CLI login behavior and local states](cli.md#oauth-login-and-connection-policy)
for timeout, callback and status details.

If the provider requires explicit client settings, put `oauth` on a canonical
server or in its `serverOverrides` entry. Portable plugin MCP files keep their
standard schema. For example, an explicit callback with dynamic registration is:

~~~json
{
  "serverOverrides": {
    "documentation": {
      "oauth": {
        "redirectUrl": "http://127.0.0.1:55432/oauth/callback",
        "dynamicRegistration": true
      }
    }
  }
}
~~~

An explicit OAuth definition requires `redirectUrl` and a `clientId`,
`clientMetadataUrl` or `dynamicRegistration: true`. Optional `scopes` request
specific permissions, and `account` separates saved grants. A confidential
client uses `clientSecretEnv` with its `clientId` and pinned `issuer`; secrets
are read from the named environment variable. OAuth cannot be combined with
literal authorization headers or URL credentials. Existing explicit settings
and saved grants are used from the first request, even if the server also accepts
anonymous access.

Credentials and recorded login requirements are encrypted under
`~/.agentcfg/credentials/oauth/`, separately from canonical definitions. Windows
uses per-user DPAPI by default. Linux and macOS require `AGENTCFG_OAUTH_KEY`,
the base64 encoding of 32 random bytes. Use the same key environment for login
and the process that starts the broker. Native harness OAuth caches are not
imported. Local status inspection never refreshes or validates a token remotely;
a storage error is reported separately from a login requirement.

## Skills

Both standalone and plugin skills require a regular `SKILL.md` with YAML frontmatter:

~~~markdown
---
name: documentation-check
description: Check official documentation when a task depends on a library API.
metadata:
  harness: codex,claude-code,cursor
---
Read the relevant documentation and cite the version used.
~~~

The name must match its discovered directory basename, use 1–64 lowercase Unicode letters, digits or hyphens, and have no leading, trailing or doubled hyphen. The description must be a nonempty string of at most 1,024 characters. The optional `license` and `allowed-tools` fields are strings; `compatibility` is a string of 1–500 characters; `metadata` is a string-to-string map. Additional frontmatter fields are parsed safely but receive no agentcfg semantics.

BOM and CRLF input are supported. Duplicate YAML keys, aliases, anchors, custom tags, malformed types and missing delimiters reject only the affected skill. No skill instructions or scripts are executed by loading.

The full skill tree is checked for broken links, cycles, size limits and special files because sync may copy that tree. Explicit links, including nested assets and a linked `SKILL.md`, are read and expanded into physical copies during sync. Aliases retain the discovered basename for installation, even when the filesystem target has a different name.

These are explicit implementation limits: configuration/skill files are limited to 1 MiB, frontmatter to 64 KiB, YAML to 32 levels and 4,096 nodes, and one skill tree to 10,000 visited entries.

Standalone directories containing the reserved `.agentcfg-origin.json` marker are generated copies and are skipped. Standalone links into the plugin source tree or a loaded plugin root are also skipped to avoid rediscovering materialized plugin skills. A rejected plugin cannot suppress unrelated standalone skills.

## Errors and precedence

| Failure | Result |
| --- | --- |
| Invalid source root, settings, or top-level canonical MCP document | `Load` returns an error |
| Invalid canonical server | Warning; other entries continue |
| Invalid/missing plugin manifest | Warning; that plugin is skipped |
| Invalid plugin MCP document or fixed component path | Warning; that component is skipped |
| Invalid plugin server or individual skill | Warning; its siblings continue |
| Missing optional plugin component | No error |
| Duplicate qualified server ID | Warning; first valid entry wins |
| Duplicate plugin manifest name | Warning; first valid plugin directory wins |

Explicit canonical servers load first and take precedence over colliding plugin IDs. Plugin directory names and server keys are processed lexically. Skills are returned sorted by qualified name. Duplicate keys are rejected at their owning JSON object boundary; semantic errors inside one server do not invalidate its siblings.

The loader does not install packages, execute client extensions, synchronize native configurations in either direction, or infer secrets. Bidirectional configuration import is not implemented.

## Examples and references

The checked-in [examples](../examples/README.md) are inactive until copied deliberately to the canonical locations. They include Chrome DevTools plus Context7, a portable plugin, and a standalone skill.

Primary format references:

- [Agent Plugins specification](https://agent-plugins.org/specification)
- [Manifest reference](https://agent-plugins.org/plugin-authors/manifest)
- [MCP server reference](https://agent-plugins.org/plugin-authors/mcp-servers)
- [Loading and discovery](https://agent-plugins.org/client-implementers/loading-and-discovery)
- [Plugin skills](https://agent-plugins.org/plugin-authors/skills)
- [Agent Skills specification](https://agentskills.io/specification)
- [Manifest schema](https://agent-plugins.org/schemas/1.0.0/plugin.schema.json)
- [MCP schema](https://agent-plugins.org/schemas/1.0.0/mcp.schema.json)
