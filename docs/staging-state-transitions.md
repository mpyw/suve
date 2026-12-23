# Stage Lifecycle

<!-- site:skip -->
> [Back to README](../README.md#staging-workflow)
<!-- /site:skip -->

This document describes the state machine that governs staging operations in suve. The staging system uses a Redux-like pattern with pure reducer functions for predictable state transitions.

## Overview

The staging system manages two types of state:
- **Entry State**: Tracks value changes (create/update/delete operations)
- **Tag State**: Tracks tag modifications (add/remove operations)

## Entry State Machine

### States

| State | Description |
|-------|-------------|
| `NotStaged` | No pending changes for this resource |
| `Create` | Resource will be created (doesn't exist on the remote) |
| `Update` | Resource value will be modified |
| `Delete` | Resource will be deleted |

### State Diagram

```mermaid
stateDiagram-v2
    [*] --> NotStaged

    NotStaged --> Create: add (resource NOT on remote)
    NotStaged --> Update: edit (differs from remote)
    NotStaged --> NotStaged: edit (same as remote) [auto-skip]
    NotStaged --> Delete: delete (resource on remote)

    Create --> Create: add (update draft)
    Create --> Create: edit (update draft)
    Create --> NotStaged: delete [also unstage tags]
    Create --> NotStaged: reset [also unstage tags]

    Update --> Update: edit (differs from remote)
    Update --> NotStaged: edit (same as remote) [auto-unstage]
    Update --> Delete: delete
    Update --> NotStaged: reset [also unstage tags]

    Delete --> NotStaged: reset
    Delete --> Delete: delete [no-op]

    note right of NotStaged
        add (resource on remote) -> ERROR
        delete (resource NOT on remote) -> ERROR
        tag/untag (resource NOT on remote) -> ERROR
    end note

    note right of Delete
        edit -> ERROR
        add -> ERROR
        tag/untag -> ERROR
    end note
```

### Transition Rules

| Current State | Action | Condition | New State | Notes |
|---------------|--------|-----------|-----------|-------|
| NotStaged | `add` | resource NOT on remote | Create | Stage new resource |
| NotStaged | `add` | resource on remote | **ERROR** | Use `edit` instead |
| NotStaged | `edit` | differs from remote | Update | Stage modification |
| NotStaged | `edit` | same as remote | NotStaged | Auto-skip (no change needed) |
| NotStaged | `delete` | resource on remote | Delete | Stage deletion |
| NotStaged | `delete` | resource NOT on remote | **ERROR** | Resource doesn't exist |
| NotStaged | `tag/untag` | resource NOT on remote | **ERROR** | Resource doesn't exist |
| Create | `add` | - | Create | Update draft value |
| Create | `edit` | - | Create | Update draft value |
| Create | `delete` | - | NotStaged | Unstage + discard tags |
| Create | `reset` | - | NotStaged | Unstage + discard tags |
| Create | `tag/untag` | - | HasChanges | Tags apply on resource creation |
| Update | `edit` | differs from remote | Update | Update draft value |
| Update | `edit` | same as remote | NotStaged | Auto-unstage (reverted) |
| Update | `delete` | - | Delete | Convert to delete |
| Update | `reset` | - | NotStaged | Unstage + discard tags |
| Delete | `edit` | - | **ERROR** | Must reset first |
| Delete | `add` | - | **ERROR** | Cannot add to delete-staged |
| Delete | `delete` | - | Delete | No-op |
| Delete | `reset` | - | NotStaged | Unstage |

### Special Behaviors

#### Auto-Skip
When editing a resource that is not staged, if the new value, type and description match the current remote ones, the operation is skipped entirely (no staging occurs).

```
remote value: "foo"
-> edit "foo" -> Skipped (same as remote)
```

#### Auto-Unstage
When editing a staged resource, if the new value, type and description match the current remote ones, the resource is automatically unstaged.

```
remote value: "foo"
-> edit "bar" -> Update staged (value="bar")
-> edit "foo" -> Unstaged (reverted to remote)
```

#### Changing Only the Type or the Description
An edit that keeps the value but gives another type or description is a change: it is staged, `diff` shows it, and it is not unstaged automatically. A type or description that could not be read counts as different.

```
remote value: "foo" (String)
-> edit "foo" --secure -> Update staged (type="SecureString")
-> diff                -> Type: String → SecureString
-> edit "foo"          -> Update staged (the staged type is kept)
```

#### Kept Staged Options
When `add` or `edit` re-stages an entry that is already staged, a value type (`--secure`/`--type`) or `--description` the command does not give keeps its staged value. Only an option given again replaces it, so an empty description cannot clear a staged one; reset the entry instead (this also drops its staged tags). The edit forms of the GUI and TUI pass a type or description only when you change it in the form. The create forms always pass what they show. An entry that is unstaged (by `reset`, or by an `edit` back to the remote value) loses them.

```
-> edit /app/config v1 --description "new desc" -> Update staged (description="new desc")
-> edit /app/config v2                          -> Update staged (value="v2", description="new desc")
```

#### Tag Cascade on Create Delete
When a `Create`-staged resource is deleted (unstaged), any associated tag changes are also discarded. This prevents orphaned tag operations that would fail on apply.

```
-> add /app/new -> Create staged
-> tag env=prod -> Tags staged
-> delete /app/new -> Both entry and tags unstaged
```

The same rule applies when `stage diff` (or the GUI/TUI review) finds that the remote of a staged Update or Delete no longer exists: the entry is auto-unstaged together with its tag changes. A key with only staged tag changes (no entry) whose remote no longer exists has its tag changes discarded the same way.

#### Resource Existence Checks
Before staging operations, suve validates that the resource state on the remote is compatible with the requested action:

| Action | Requirement | Error |
|--------|-------------|-------|
| `add` | Resource must NOT exist on the remote | "cannot add: resource already exists, use edit instead" |
| `delete` | Resource must exist on the remote (or be staged as Create) | "cannot delete: resource not found" |
| `tag/untag` | Resource must exist on the remote (or be staged as Create) | "cannot tag/untag: resource not found" |

This prevents common mistakes like:
```
-> add /app/existing   -> ERROR (resource exists, use edit)
-> delete /app/missing -> ERROR (resource not found)
-> tag /app/missing    -> ERROR (resource not found)
```

For staged `Create` resources, `delete` unstages instead of erroring, and `tag/untag` is allowed (tags will be applied when the resource is created).

## Tag State Machine

### States

| State | Description |
|-------|-------------|
| `Empty` | No pending tag changes |
| `HasChanges` | Has pending tag additions and/or removals |

### State Diagram

```mermaid
stateDiagram-v2
    [*] --> Empty

    Empty --> HasChanges: tag (value != remote)
    Empty --> Empty: tag (value = remote) [auto-skip]
    Empty --> HasChanges: untag (key exists on remote)
    Empty --> Empty: untag (key not on remote) [auto-skip]

    HasChanges --> HasChanges: tag (add/update)
    HasChanges --> HasChanges: untag
    HasChanges --> Empty: all changes cleared [auto-unstage]

    note right of Empty
        Resource NOT on remote
        AND NOT staged as Create
        -> ERROR for tag/untag
    end note

    note right of HasChanges
        Entry=Delete -> ERROR for tag/untag
    end note
```

### Tag Change Tracking

Tags are tracked with two sets:
- **ToSet**: Tags to add or update (key-value pairs)
- **ToUnset**: Tag keys to remove

### Transition Rules

| Action | Condition | Result |
|--------|-----------|--------|
| `tag key=value` | key not on remote or value differs | Add to ToSet |
| `tag key=value` | key on remote with same value | Auto-skip |
| `tag key=value` | key in ToUnset | Remove from ToUnset, add to ToSet |
| `untag key` | key exists on remote | Add to ToUnset |
| `untag key` | key not on remote | Auto-skip |
| `untag key` | key in ToSet | Remove from ToSet, add to ToUnset if on remote |

The commands compare with the resource's current tags. When suve may not read the tags, nothing is skipped: the change is staged, and applying it can change nothing. A resource staged as Create has no tags yet, so `tag` always stages there, and `untag` only takes back a staged tag. A skipped tag is not staged, so applying to Azure Key Vault with `--no-keep-tags` drops it with the others.

### Delete-Staged Restriction

Tag operations (`tag`/`untag`) are blocked when the entry is staged for deletion. This prevents meaningless tag changes on resources that will be deleted.

```
-> delete /app/config -> Delete staged
-> tag env=prod -> ERROR: cannot modify tags on delete-staged resource
```

`stage import --merge` keeps the same rule. When the merged result stages a key for deletion and also has tag changes for it, import drops the tag changes and prints a warning.

## Conflict Detection

When applying changes, suve checks for conflicts by comparing the `BaseModifiedAt` timestamp (recorded at staging time) with the current remote `LastModified` time. Any difference is a conflict, also an earlier time: Secrets Manager reports when the current version was created, so rolling a secret back to an older version moves the time back.

| Operation | Conflict Condition |
|-----------|-------------------|
| Create | Resource now exists on the remote |
| Update | Remote modified time differs from the base |
| Delete | Remote modified time differs from the base |

The base is recorded when an Update or Delete is first staged and kept while the entry stays staged: a later `edit`, a `delete` that turns an Update into a Delete, a repeated `delete`, and a `reset` restore (`reset NAME#VERSION`) all reuse the existing base. An out-of-band write made after the first staging is therefore still detected. Once the entry is unstaged (plain `reset`, or an `edit` back to the remote value), the next staging records a fresh base. An edit made in an editor or a form takes the modified time of the remote value it showed, so a write made while it is open is detected too.

An apply can write the value of a resource and then fail on its tags. The tags stay staged, and suve moves their base past its own write, so running apply again is not a conflict. For tags staged together with a Create, this is when they first get a base. suve moves the base only when the remote still holds the value that was staged. Otherwise, or when the remote cannot be read, somebody else may have written in between, and the next apply reports a conflict. A write by somebody else that leaves the same value, such as a tag change on Key Vault, goes unnoticed if it happens during the apply. When the value itself fails, its tags are not applied and stay staged with it.

The check fails closed. If suve cannot read a staged resource's current state for a reason other than "not found" (for example throttling, a network error, or a policy that denies the read), it cannot prove there is no conflict. Apply then stops before writing anything and reports the error for each resource it could not check. This includes a resource that exists but cannot be read (for example a binary Secrets Manager value). A resource that no longer exists is not a conflict: there is no newer version to lose. A staged Delete of it then succeeds, and a staged Update fails with "not found" and stays staged. The exception is a secret that suve cannot read, applied with `--ignore-conflicts`: suve then cannot tell that it is gone, and most services create it again.

Use `--ignore-conflicts` to force apply despite conflicts. It also skips the check, so it applies even when the check cannot run.

It does not help with a staged Create: a resource that exists cannot be created again. `edit` does not help either, because it keeps the staged Create. Use `reset NAME`, then `edit NAME`. `reset` also drops the staged tag changes, so stage them again. The conflict message says this.

> **Timestamp precision.** Update/Delete conflicts are detected only when the remote `LastModified` *differs* from the recorded `BaseModifiedAt`. On providers whose modified time is second-granular (notably Azure Key Vault), an out-of-band write that lands in the same wall-clock second as the recorded base compares as equal, so it is not flagged as a conflict and can be overwritten on apply. The window is narrow and inherent to the provider's timestamp precision.

## Implementation

The state machine is implemented in `internal/staging/transition/`:

- `state.go`: State type definitions
- `staged_tags.go`: The staged tag changes (`StagedTags`)
- `action.go`: Action type definitions
- `reducer.go`: Pure reducer functions (`ReduceEntry`, `ReduceTag`)
- `executor.go`: Persists reducer results to the store
- `load.go`: Loads the current entry and tag state from the store (`LoadEntryState`, `LoadStagedTags`)

The reducer functions are pure (no side effects) and deterministic, making the staging behavior predictable and testable.
