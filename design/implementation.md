# Implementation notes

This file records design decisions and implementation details. The short, always-loaded instructions are in [AGENTS.md](../AGENTS.md).

## Project Overview

**suve** (**S**ecret **U**nified **V**ersioning **E**xplorer) is a Git-like CLI (and Wails/Svelte GUI) for multi-cloud secret and parameter management across AWS (Parameter Store + Secrets Manager), Google Cloud (Secret Manager), and Azure (Key Vault + App Configuration). It offers Git-style commands (`show`, `log`, `diff`, `list`, `tag`, `untag`) with revision syntax (`#VERSION`, `~SHIFT`, `:LABEL`) and a staging workflow (`stage add|edit|delete|status|diff|apply|reset`, alias `stg`) for batched writes.

## Where things live

- **Domain model** — `internal/domain`: the provider-neutral types (`Entry` with `Extra []Field`, `Version`, `Tag`, `ValueType`, `Field`) that every layer speaks.
- **Provider seam** — `internal/provider`: the `Reader`/`Writer`/`Tagger`/`Store` interfaces, `Registry`, `Scope`, opaque `VersionRef`, errors, and `Target` (`target.go`: the ordered `{Label, Value}` segments every UI shows for "who am I connected to", from `Scope.Target()`; `binding.ResolveTarget` fills a pending AWS target from STS). Provider selection lives in `internal/provider/detect` (env-detected flat aliases) + `registry.go`.
- **Provider adapters** — `internal/provider/{aws,gcloud,azure}`: each cloud's SDK-backed implementation. Each provider root package holds its `Factory`, client bootstrap, and (for AWS) config loading and the STS identity lookup (`aws.LoadConfig`, `aws.LoadIdentity`). Each service adapter is a subpackage named after the cloud product, since the service axis is already `provider.Kind`: `aws/parameterstore`, `aws/secretsmanager`, `gcloud/secretmanager`, `azure/appconfig`, `azure/keyvault`. Two SDK-free vocabulary packages sit under the adapters because the CLI, TUI and GUI import them directly: `aws/paramtype` (the SSM type names `String`/`SecureString`/`StringList`) and `azure/appconfig/namespaces` (the `--namespace` filter and literal grammar). `internal/provider/builtin` composes the registry with all three; CLI, GUI and TUI build from it.
- **Use cases** — `internal/usecase/{param,secret,tagging,staging}`: business logic. `param`/`secret` are the provider-neutral service-axis core that the CLI, GUI and TUI share for every provider: they take a name plus an opaque version suffix and return opaque string versions, labels, and `Extra` fields. `tagging` is the shared direct tag/untag use case. Provider-specific rendering (AWS ARN, integer versions, id truncation) lives in the CLI presenters under `internal/cli/commands/<cloud>`, and provider-specific extensions (App Configuration's namespace listing) reach the use cases through small CLI-side adapters.
- **CLI commands** — `internal/cli/commands/{aws,gcloud,azure}` for provider groups: one flat package per service (`aws/{param,secret}`, `gcloud/secret`, `azure/{param,secret}`) with one file per subcommand (`create.go` exposes `CreateCommand()`, and so on). Stage commands are one `stage.go` in each provider root (`aws/stage.go`, `gcloud/stage.go`, `azure/stage.go`), holding every staged service's config and subgroup plus the all-service commands. Each provider root package owns its group, its `Flat*Command` constructors for the env-detected aliases, and any group-level flag (`gcloud` owns `--project`). Each provider's context keys, store resolvers and staging-scope resolvers live in `internal/cli/commands/<cloud>/internal`. The provider-neutral scaffold is the flat `internal/cli/commands/generic` package (`show.go`, `log.go`, `diff.go`, `list.go`, `tag.go`, `untag.go`). Wiring is in `internal/cli/commands/app.go` and `internal/cli/commands/internal` (the shared registry `Store(ctx, scope, kind)` plus `StrategyFactory`/`ParserFactory`).
- **Staging** — `internal/staging`: the reducer-based transition state machine (`transition/`) over a keychain-encrypted file store (`store/file`, the only backend). Each per-provider strategy is one `<provider>_<service>.go` file (`aws_param.go`, `aws_secret.go`, `google_cloud_secret.go`, `azure_param.go`, `azure_secret.go`). The versioned ones share `versioned.go` (`versionedStrategy[H]` plus a per-provider hooks type); App Configuration's unversioned strategy stands alone. `internal/staging/cli` holds the shared stage command builders; its `global_*.go` files are the provider-wide (all-service) `stage status|diff|apply|reset` that AWS and Azure wire, built on the per-service use cases plus `usecase/staging.GlobalApplyUseCase` (every service is conflict-checked before any is applied).
- **Staging binding** — `internal/staging/binding`: the one per-(provider, kind) lookup that the CLI, GUI and TUI share for the version grammar (`SplitSpec`, which the GUI uses to split `name#VERSION`), the store-less parser, the staging strategy over a store, the scope that keys staging state (Azure splits its two services; AWS resolves the STS identity), and the App Configuration namespace override. Add a provider here, not in each UI.
- **Version parsers** — the flat `internal/version` package. Three grammars parse `#VERSION` / `:LABEL` / `~SHIFT`: `NumericGrammar` (integer versions), `OpaqueGrammar` (opaque ids, with or without staging labels) and `BareGrammar` (unversioned; the whole argument is the name). `products.go` binds each product to one: `version.AWSParameterStore`, `version.AWSSecretsManager`, `version.GoogleCloudSecretManager`, `version.AzureKeyVault`, `version.AzureAppConfiguration`. `spec.go` holds the parsed `Spec` every grammar returns, and `parse.go` (with `shift.go`) is the shared engine the grammars build their `Parse` on. Each versioned grammar's `Suffix` rebuilds the suffix that callers hand to the use cases, and every grammar's `Split` returns the name and that suffix in one call. The package knows nothing about the CLI: each `diff.go` under `internal/cli/commands/<cloud>/<service>` wraps `generic.ParseDiffArgs` (`internal/cli/commands/generic/diff.go`) with its grammar and usage string (`parseDiffArgs`).
- **Capabilities** — `internal/capability`: the provider×service matrix every UI gates controls on (`All`, plus `Provider`, `Service` and `DisplayName` lookups). Add a capability here instead of checking the provider in a UI.
- **GUI** — `internal/gui` (Wails v3 app; `App` is its one service) + `internal/gui/frontend` (Svelte + Playwright; the generated bindings are in `frontend/bindings/`). On Linux the default build uses GTK4 + webkitgtk-6.0 and `-tags gtk3` selects GTK3 + webkit2gtk-4.1 (the `_webkit2_41` release assets). `app.go` holds the `App`, its lifecycle and the store/parser/strategy resolution, `scope.go` the scope selection and hydration, and `staging*.go` the staging bindings by concern (DTOs, status, mutate, apply, transfer). "Apply All" is `StagingApplyAll`, built on `usecase/staging.GlobalApplyUseCase` like the CLI's all-service apply. The sidebar scope form is built from capability `scopeFields` through `frontend/src/lib/scopeFields.ts`.
- **TUI** — `internal/tui`: the app shell (`app.go` update and key routing, `mouse.go`, `view.go`, `actions.go` for the dialogs and staging flows it opens) over subpackages for pages, dialogs and components. `internal/tui/data` is its data seam: `data.go` (the `Source` interface and shared types), `param_source.go`/`secret_source.go`, `mutator*.go`, and the staging seam `stage.go` (its `StagingApplyAll` runs the Staging tab's apply-all through `usecase/staging.GlobalApplyUseCase`, like the CLI's all-service `stage apply`).
- **UI launch** — `--tui` and `--gui` register through `RegisterLaunchMode` in `internal/cli/commands/launch.go` (flags to scope, group to provider, subgroup to service). Env hydration (`detect.HydrateScope`) and the "exactly one active provider" rule for a bare launch (`detect.Result.UniqueProvider`, counting param + secret + stage) live in `internal/provider/detect`.

## Non-obvious invariants

- **SDK confinement**: only `internal/provider/<cloud>/**` may import that cloud's SDK. Enforced by `internal/architecture_test.go` and the depguard linter (`.golangci.yaml`).
- **Interface segregation**: `provider.Store = Reader + Writer + Tagger`. Versions are opaque `provider.VersionRef` values produced by an adapter and passed back to it — never parsed by callers.
- **io.Writer everywhere**: commands write to an injected `io.Writer`, never directly to stdout, so output is testable.
- **Staging store**: keychain-encrypted (zalando/go-keyring), scope-keyed under `~/.suve/staging/{scope.Key()}/` with per-service `param.json`/`secret.json`; `SUVE_STAGING_KEY` overrides the keychain data key (used in CI/tests). Raw-key files (crypt format v3) bind `scope.Key()` and the file name as AES-GCM associated data; legacy v2 files are still read and re-encrypted on the next write.
- **Export/import**: each snapshot is a plaintext JSON envelope `{version, provider, scope, service, payload}` whose `payload` is Argon2id-passphrase-encrypted (or plaintext when the passphrase is empty); the scope is embedded and validated on import. `export` flags: `--keep`, `--yes`/`--force`, `--passphrase-stdin` (no `--merge`/`--overwrite`). `import` flags: `--merge`/`--overwrite` (mutually exclusive), `--yes`, `--passphrase-stdin`, `--allow-scope-mismatch` (no `--keep`).
- **Two naming axes**: provider axis (`aws`/`gcloud`/`azure`) × service axis (`param`/`secret`/`stage`). Service-axis names are shared by all providers and are never provider-marked; only the provider axis carries a marker. Flat `param`/`secret`/`stage` CLI commands are env-detected aliases that may resolve to any active provider.

## Development commands

```bash
mise test                  # unit tests
mise lint                  # tidy-check, golangci-lint, deadcode, then declscope shrink and declscope under every build configuration
mise deadcode              # deadcode gate only (test-only helpers waived in .github/deadcode-allow.txt)
mise tidy-check            # fail if the root or gui/ module is not tidy (fix: `go mod tidy` in that module), or Go version pins drift from go.mod
mise declscope             # declscope shrink, then declscope: no tags, production+e2e (host OS), production+e2e (windows), gui/ module
mise build-cli             # build bin/suve (CLI)
mise build-gui             # build bin/suve with the GUI frontend embedded
mise generate-gui-bindings # regenerate the Wails bindings in frontend/bindings (rebuild GUI afterward)
mise gui-dev               # run the GUI with frontend hot reload
mise e2e-aws               # e2e against localstack (AWS param/secret/staging)
mise e2e-gcloud            # e2e against the Google Cloud emulator
mise e2e-azure-appconfig   # e2e against Azure App Configuration
mise e2e-azure-keyvault    # e2e against Azure Key Vault
mise coverage              # unit coverage
mise coverage-e2e-aws      # AWS e2e coverage
mise coverage-all          # combined coverage
mise clean                 # sweep leftover test containers/volumes

# Dev shell: start emulators + inject env for the chosen cloud(s), then a shell.
mise run bash --aws --gcloud --azure
```

See `mise.toml` for the full task list, including local seeding (`seed-*`, `seed-build`) and demo-recording tasks.

`gui/` is a separate Go module (the standalone GUI entry point that `mise gui-dev` runs) that replaces `github.com/mpyw/suve` with `../`. After a dependency change in the root `go.mod`, run `go mod tidy` in `gui/` too. declscope cannot load an untidy module.

declscope reads only the files the current build configuration selects. A file behind `//go:build` is never read, and a package whose files are all behind one is not listed at all. Its `-tags` flag does nothing: pass tags through `GOFLAGS`, and set `GOOS` for OS-specific files:

```bash
GOFLAGS=-tags=production,e2e declscope ./...
GOOS=windows GOFLAGS=-tags=production,e2e declscope ./...
```

`mise declscope` runs `.github/scripts/check-declscope.sh`, which covers every configuration the host can type-check: no tags, `production,e2e` on the host OS, `production,e2e` for `windows`, and the `gui/` module with the host tags. The Linux and macOS Wails backends use cgo, so CI runs the script on both a Linux and a macOS runner.

The script runs `declscope shrink` under every configuration before the analyzer. shrink reports the exported declarations that nothing outside their `internal/` package uses (`declscope shrink -fix ./...` unexports them), and an unexported declaration becomes private to its file, which only the analyzer checks. It judges only the `internal/` directories nested below the root one: the `gui/` module can import the root `internal/`, so shrink prints "not judged" for those packages. Silence a report with `//declscope:ignore overexported // <reason>`; a bare `//declscope:ignore` does not reach it.

The `declscope-authoring` and `declscope-adoption` skills are vendored from the declscope release and are overwritten on each bump, so keep repository-specific notes here, not in those skills.

## Testing

- **Unit**: each package has `*_test.go`; provider behavior is mocked via `internal/provider/providermock`.
- **E2E**: `e2e/` runs against emulators (localstack for AWS, plus Google Cloud and Azure), covering each provider's available services (param and/or secret) plus staging; select a suite with the `e2e-*` tasks above.
- **GUI**: `internal/gui/frontend/tests` uses Playwright (`npm run test` / `npm run test:ui` from that directory).
- User-visible behavior is expected at all three layers (Go unit + e2e + GUI Playwright) where applicable.
- **Mutation testing**: `mise mutation` changes `internal/usecase/staging` and `internal/staging/transition` in small ways, and lists the changes that the tests of the same package do not notice. For the rest of the staging code, run `mise mutation ./internal/staging`. Run it after a change to staging logic. A listed change needs a test, unless a test of another package notices it or it makes no difference (such as `len(x) > 0` to `len(x) >= 0` before a loop).
- Test helpers use `github.com/samber/lo` (pointer helpers) and `github.com/stretchr/testify` (assertions).
- **Formal specification**: `spec/` describes the staging of one resource, and unit tests replay it on the real code. See below.

## Formal specification of staging

`spec/` is written in [FSL](https://gitlab.com/fsl-lang/fsl) and checked with `fslc`, which mise installs.

| File | Role |
|------|------|
| `spec/requirements/staging.fsl` | What staging promises: rules, examples and forbidden sequences. Review this file first |
| `spec/design/staging.fsl` | How the use cases behave, one action per use case, with the claims that must hold in every state |
| `spec/design/staging_refines_requirements.fsl` | Maps the design to the requirements |
| `spec/design/staging.tsv` | Generated: every reachable state, and where every action leads |

Each step is checked against the one before it:

1. `mise spec` proves the requirements and the design, and that the design allows nothing that the requirements forbid. It also fails when the table is not current. It is a CI job of its own.
2. `TestLifecycle_MatchesSpec` replays every row of the table on the real code, for the staging strategy of each service. It exists three times, on top of `internal/usecase/staging/lifecycletest`:
   - `internal/usecase/staging`: the use cases, which the CLI commands call. AWS parameters are also applied by name and through the all-service apply.
   - `internal/tui/data`: the services behind the TUI's pages and dialogs.
   - `internal/gui`: the bindings that the GUI's screens call.

   `Skip` in each test lists what that frontend does not have, or does differently. App Configuration has no versions, and no conflicts of an existing setting, so `lifecycletest` skips those. The choice of the call, made in the pages, dialogs and Svelte code, is not covered.

To change the behavior of staging, change the requirements if the promise changes, then the design, run `mise spec-table`, and make the code pass the test. A new command also needs a case in each of the three tests, and a new `foreign*` action one in `lifecycletest`.

The specification covers one resource with two values and one tag key, and leaves out what the `ASSUME-` lines at the top of the design name. Several keys, import and export, attributes such as the value type, and store failures have ordinary tests only. The proof that the design keeps the requirements works in one direction: a design that refuses too much passes it. The replay then fails, unless the code refuses the same. Review the change of the table for that.

The `fsl`, `fsl-verify`, `fsl-requirements`, `fsl-design` and `fsl-from-code` skills are vendored unchanged from the FSL release that `mise.toml` pins (Apache-2.0). Replace them on each bump. They link to other FSL skills that are not vendored.

## Skills & docs

Load the matching skill under `.agents/skills/` before non-trivial work; each holds the *why* so this file stays lean.

- **provider-seam-invariants** — touching `internal/provider/**` or `internal/domain/**`: neutral model, opaque version refs, typed write/delete options, interface segregation, SDK confinement.
- **provider-selection-and-registry** — wiring a top-level command group, adding a cloud, or touching `registry.go`/`detect/`/`internal/staging/binding`/`internal/cli/commands/launch.go`/`internal/cli/commands/internal/client.go`/`internal/cli/commands/<cloud>/internal`: how a provider is selected, how the registry composes backends and scopes, the shared staging binding, and the TUI/GUI launch scope.
- **staging-state-machine** — changing reducers/executor in `internal/staging/transition/` or reasoning about add/edit/delete/tag transitions, auto-skip/unstage, tag cascade, or conflict detection.
- **suve-cli-map** — the per-provider capability, versioning, and alias matrix without reading the full option tables.
- **add-provider-adapter** — adding a cloud adapter (or a new service under one): the `Store` interface, SDK confinement, error mapping, version parsing, CLI/registry wiring, staging.
- **add-e2e-emulator** — wiring an emulator-backed e2e seam: env gate, `compose.test.yaml` service, `mise e2e-<provider>` task, closed-network CI job, coverage upload.
- **gui-change** — changing `internal/gui/**`: bindings-regenerate-then-rebuild rule, capability-driven UI, server-side guards, async-load checklist.
- **refresh-demo-gifs** — re-recording CLI/TUI/GUI demo GIFs: record scripts, robust selectors, output-drift triggers, frame verification, Git LFS.
- **bug-audit-epic** — running a codebase- or subsystem-wide bug audit: parallel investigators, adversarial verification, severity-grouped epic with linked sub-issues.
- **bug-fix-pr** — turning one filed bug into a fix PR: reproduce, fix at the cited site, add regression tests at every layer, run gates.
- **feature-epic-breakdown** — planning a multi-PR feature or cross-cutting refactor as a layer-ordered epic with standalone sub-issues.
- **docs-audit** — keeping docs in sync: sweep command tables/env-vars/paths against the real CLI, current-state-only, consistent terminology, aqua-registry tracking.
- **docs-site-pages** — restructuring the README or the GitHub Pages site generated from it (left-nav, section reorg, per-provider docs): the `build-docs-site.py` split + literate-nav pipeline, its HTML-comment directives (`nav-group`/`site:skip`) and site-only transforms, the python-markdown gotchas GitHub hides, and the `mise docs-build` gate.
- **release-highlights** — authoring the `## Highlights` section of a GitHub release: when a release earns one, the fixed format (bold lead + breaking-change note, `###` subsections, PR-referenced bullets), and prepending it to the auto-generated notes.
- **collection-idioms** — writing/reviewing Go that builds or transforms slices/maps: prefer `samber/lo`, `lo/it`, and stdlib `slices`/`maps` utilities over hand-rolled `make`/`range`/`append`; keep explicit loops only for complex side effects/control flow.

For user-facing reference see `README.md` and `docs/{aws,azure,gcloud}.md`. The staging state machine's authoritative reference is `docs/staging-state-transitions.md`.

## Code style

- Follow standard Go conventions; use `urfave/cli/v3` for CLI structure.
- Commands write to `io.Writer`, not directly to stdout.
- Error messages should be user-friendly.
- Reference docs are current-state-only: no historical/migration language (that belongs in release notes).

## Refactoring gates

1. **Tests pass**: `mise test` after changes.
2. **Lint passes**: `mise lint` after changes.
3. **E2E** (optional, for command-behavior changes; needs Docker): `mise e2e-aws` (and provider-specific `e2e-*` as relevant).
