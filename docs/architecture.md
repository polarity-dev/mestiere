# Architecture

```mermaid
flowchart LR
  subgraph Registry["Registry (git)"]
    R1["skills/&lt;ns&gt;/&lt;skill&gt;/SKILL.md"]
    R2["skills/&lt;ns&gt;/_shared/"]
  end
  subgraph Cache["Local cache"]
    M["Bare mirror per registry"]
  end
  subgraph Project["Project"]
    Y["skills.yaml<br/>install + lock"]
    A[".agents/skills/&lt;ns&gt;-&lt;skill&gt;"]
    C[".claude/skills/…"]
    K[".kiro/skills/…"]
  end
  Registry -- "git fetch" --> M
  M -- "resolve + hash" --> Y
  M -- "materialize" --> A
  A -- "symlink" --> C
  A -- "symlink" --> K
```

`add` and `update` resolve `install` against the registry mirror and write `lock`. `sync` compares the lock with the skill folders on disk and applies only the steps it can prove are safe: install, upgrade, link, unlink, remove.

## Safety model

The lock is the only state mestiere keeps. There's no hidden database or marker file to get out of sync. Before replacing or deleting a folder, mestiere checks the folder itself:

1. It computes the git tree hash of the folder on disk, skipping hidden files such as `.DS_Store` and editor swap files. A published version's hash is computed the same way, without the skill's `README.md`, which is never installed.
2. It looks up the registry skill that matches the folder's name, and every version that skill has had in the registry's history.
3. Only if the hash matches one of those versions is the folder an untouched install, and only then is it safe to replace or remove.

```mermaid
flowchart TD
  F["Folder in a skills directory"] --> L{"Listed in the lock?"}
  L -- yes --> H{"Hash matches<br/>the locked version?"}
  H -- yes --> OK["Nothing to do"]
  H -- no --> P1{"Matches an older<br/>published version?"}
  P1 -- yes --> UP["Upgrade to the locked version"]
  P1 -- no --> STOP["Stop: local changes<br/>(--force or eject)"]
  L -- no --> W{"Was it in the lock, at start<br/>or in a committed skills.yaml?"}
  W -- no --> KEEP
  W -- yes --> N{"Name and content match<br/>a published registry skill?"}
  N -- yes --> RM["Remove: dropped from skills.yaml"]
  N -- no --> KEEP["Leave alone: your skill"]
```

Everything else is reported and left alone: local edits, your own skills, and renamed or customized copies. `--force` is always an explicit choice. The same check makes routine team workflows work without extra steps:

| Situation | Result |
|---|---|
| A teammate updates a skill; you pull and run `sync` | Your older, unmodified copy is upgraded |
| A teammate removes a skill; you pull and run `sync` | The leftover folder is removed |
| You edited an installed skill | `sync` stops and suggests `--force` or `eject` |
| You copied a skill to make your own | The copy is never touched |
| Offline, with a cached registry | `sync` installs from the cache |

## Registry layouts

A registry has one of two layouts, recorded per registry in `skills.yaml`:

| Layout | Recognized by | Skills | Installed name |
|---|---|---|---|
| mestiere (default) | `registry.yaml` at the root | `skills/<ns>/<ns>-<skill>/` | `<ns>-<skill>` |
| `skills` | no `registry.yaml`, at least one `skills/<name>/SKILL.md` or `.agents/skills/<name>/SKILL.md` | `<path>/<name>/` | `<name>` |

`registry add` detects the layout once and writes it; it isn't re-detected later. In code, a skill of the `skills` layout is a `naming.Spec` with an empty namespace, so resolving, locking, syncing and the history check share one path. A `skills` registry has no `_shared` folder, so links leaving a skill are rejected as they are anywhere else.

## Agent copies

A `skills` registry can ship a different copy of a skill per agent, such as `.claude/skills/<name>` next to `.agents/skills/<name>`. `path` in `skills.yaml` maps `agents`, the store, and agent IDs to registry folders; `registry add` fills it with the agent folders that hold a skill of the same name.

The store copy is always installed into `.agents/skills`. An agent whose copy exists and differs gets it as a real folder in its own skills folder instead of a link, and the lock records its `path` and `tree` under `agents`. Every safety check uses the copy the folder is supposed to hold. A folder counts as published when it matches any copy's history, so it can switch between a link and an own copy when the registry adds or drops one. Agents that read `.agents/skills` directly, such as Codex, always get the store copy.

## Subagents

Subagent definitions, such as `.claude/agents/<skill>-reviewer.md`, live outside skill folders, next to the user's own. `subagents` in `skills.yaml` maps agent IDs to registry folders. A skill owns the files there named `<skill>.<ext>` or `<skill>-<anything>`; the lock hashes them as one tree per agent, built with `fsx.HashEntries` from the registry and `fsx.FilesHash` on disk, so the same safety checks apply as for a skill folder. Files are written through a staging folder and renamed one by one. Each installed set gets two `.gitignore` patterns, added and removed by `sync`. Cleanup only looks at names `wasInstalled` accepts, so a user's file is never a candidate unless it carries an installed skill's name and published content.

Registries with the `skills` layout are often whole projects. Their mirror is a partial clone (`--filter=blob:none`) of the one branch or tag in `ref`: commits and trees come down at once, and git fetches file contents when a skill is read. The history check walks that ref only, which covers every version this project can have installed from it.

## Packages

All code lives in `internal/`:

| Package | Responsibility |
|---|---|
| `cli` | Cobra commands, output, interactive pickers |
| `project` | Resolving `install` into the lock, sync, status, doctor, add/remove/update/eject/track |
| `registry` | Bare mirrors, catalog, materializing skills with shared files, history lookups, cache |
| `manifest` | `skills.yaml` read and write with comments preserved |
| `fsx` | Git-compatible tree hashing, on disk and from object IDs; safe copy and replace |
| `gitignore` | The default rule and per-skill exceptions, checked through `git check-ignore` |
| `authoring` | Registry scaffolding and lint |
| `naming`, `skillmd`, `agents` | Name rules, `SKILL.md` frontmatter, the harness table |

## Design decisions

- **The system `git` binary, not a Go git library**, so authentication works exactly as it does for the user's own `git`.
- **Git tree hashes as content identity.** A skill's identity is the tree ID of its installed folder, so changes are detected per skill. For skills without shared links it's the registry's own tree ID.
- **History as proof of ownership.** Ownership is never recorded in a state file. It's decided by whether a folder's content was ever published.
- **Flat installs, namespaced registries.** Harnesses discover skills one level deep, so namespaces exist in the registry and in the installed names, not as folders.
- **Writes go through a temporary sibling folder,** which is then renamed into place, so an interrupted run never leaves a half-written skill.
