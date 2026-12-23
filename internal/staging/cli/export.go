package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/samber/lo"
	"github.com/urfave/cli/v3"

	"github.com/mpyw/suve/internal/cli/confirm"
	"github.com/mpyw/suve/internal/cli/output"
	"github.com/mpyw/suve/internal/cli/passphrase"
	"github.com/mpyw/suve/internal/cli/terminal"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store/file"
	usestaging "github.com/mpyw/suve/internal/usecase/staging"
)

// exportEnvelopeTarget adapts file.WriteEnvelopeFile to the export use case's
// EnvelopeWriter port. It binds the destination path resolver, the scope (kept
// in the plaintext header), and the passphrase, so the use case only supplies
// the service and its state.
type exportEnvelopeTarget struct {
	scope      provider.Scope
	passphrase string
	// pathFor resolves the per-service destination path. For a service-specific
	// export it always returns the single target file; for a global export it
	// returns <dir>/<service>.json.
	pathFor func(staging.Service) string
}

// WriteEnvelope writes svc's state to its resolved destination path.
func (t *exportEnvelopeTarget) WriteEnvelope(_ context.Context, svc staging.Service, state *staging.State) error {
	return file.WriteEnvelopeFile(t.pathFor(svc), t.scope, svc, state, t.passphrase)
}

// exportFlags returns the flags shared by the global and service-specific export
// commands. Export always writes the working area out wholesale, so there is no
// --merge / --overwrite here.
func exportFlags() []cli.Flag {
	return []cli.Flag{
		&cli.BoolFlag{
			Name:  "keep",
			Usage: "Keep staged changes in the working staging area after exporting",
		},
		&cli.BoolFlag{
			Name:    flagYes,
			Aliases: []string{flagForce},
			Usage:   "Overwrite existing export file(s) without confirmation",
		},
		&cli.BoolFlag{
			Name:  flagPassphraseStdin,
			Usage: usagePassphraseStdin,
		},
	}
}

// errExportEmptyPassphrase rejects an empty --passphrase-stdin passphrase on export.
var errExportEmptyPassphrase = errors.New(
	"empty passphrase read from stdin; omit --passphrase-stdin to export as plain text",
)

// NewGlobalExportCommand creates the global `stage export <dir>` command. It
// writes <dir>/param.json and <dir>/secret.json, one file per service that has
// staged changes (empty services are skipped). The resolver determines the
// provider staging scope; its CommandPath renders the help examples.
func NewGlobalExportCommand(gcfg GlobalConfig) *cli.Command {
	return &cli.Command{
		Name:      "export",
		Usage:     "Export staged changes to a directory (one file per service)",
		ArgsUsage: "<dir>",
		Description: strings.ReplaceAll(`Export staged changes from the working staging area to a directory.

Writes one file per service that has staged changes:
   <dir>/param.json    staged parameter changes
   <dir>/secret.json   staged secret changes

Only services with staged changes are written. The directory is created if
needed. Each file is a plaintext JSON envelope whose payload is encrypted when
a passphrase is supplied (empty passphrase = plaintext).

By default the working staging area is cleared after exporting; use --keep to
retain it.

EXAMPLES:
   {path} export ./backup                       Export all staged changes to ./backup
   {path} export ./backup --keep                Export but keep the working staging area
   echo "secret" | {path} export ./backup --passphrase-stdin   Encrypt with passphrase from stdin`, "{path}", gcfg.CommandPath),
		Flags:  exportFlags(),
		Action: exportAction("", gcfg.ScopeResolver),
	}
}

// NewExportCommand creates a service-specific `stage <svc> export <file>`
// command that writes the single service to <file>.
func NewExportCommand(cfg CommandConfig) *cli.Command {
	parser := cfg.ParserFactory()
	service := parser.Service()

	return &cli.Command{
		Name:      "export",
		Usage:     fmt.Sprintf("Export staged %s changes to a file", cfg.ItemName),
		ArgsUsage: "<file>",
		Description: renderHelp(cfg, `Export staged {item} changes from the working staging area to a file.

The file is a plaintext JSON envelope whose payload is encrypted when a
passphrase is supplied (empty passphrase = plaintext). The parent directory is
created if needed.

By default the {item} entries are cleared from the working staging area after
exporting; use --keep to retain them.

EXAMPLES:
   {path} export ./{name}.json                     Export staged {item} changes
   {path} export ./{name}.json --keep              Export but keep the working staging area
   echo "secret" | {path} export ./{name}.json --passphrase-stdin   Encrypt with passphrase from stdin`),
		Flags:  exportFlags(),
		Action: exportAction(service, cfg.ScopeResolver),
	}
}

// exportPassphrase prompts for the encryption passphrase once per command.
// It returns the passphrase (empty means plaintext), whether the user cancelled,
// and any error. --passphrase-stdin reads from stdin and rejects an empty
// passphrase; otherwise a TTY is prompted
// interactively and a non-TTY falls back to plaintext with a warning.
func exportPassphrase(cmd *cli.Command, stdin *bufio.Reader) (pass string, cancelled bool, err error) {
	prompter := &passphrase.Prompter{
		Stdin:  cmd.Root().Reader,
		Stdout: cmd.Root().Writer,
		Stderr: cmd.Root().ErrWriter,
	}
	prompter.UseBufReader(stdin)

	switch {
	case cmd.Bool(flagPassphraseStdin):
		pass, err = prompter.ReadFromStdin()
		if err != nil {
			return "", false, fmt.Errorf("failed to read passphrase from stdin: %w", err)
		}

		// --passphrase-stdin asks for an encrypted export, and an empty
		// passphrase would silently select the plaintext envelope (e.g. an unset
		// variable piped in, or </dev/null).
		if pass == "" {
			return "", false, errExportEmptyPassphrase
		}

		return pass, false, nil
	case terminal.IsTerminalWriter(cmd.Root().ErrWriter) && terminal.IsTerminalReader(cmd.Root().Reader):
		pass, err = prompter.PromptForEncrypt()
		if err != nil {
			if errors.Is(err, passphrase.ErrCancelled) {
				return "", true, nil
			}

			return "", false, fmt.Errorf("failed to get passphrase: %w", err)
		}

		return pass, false, nil
	default:
		// No interactive session (stderr not a TTY, or stdin is piped): do not
		// prompt — reading a piped stdin here would consume a line meant as data.
		// Fall back to plaintext with a warning, as in the fully non-TTY case.
		prompter.WarnNonTTY()

		return "", false, nil
	}
}

// exportServices returns the services that will actually be written for this
// command: the single requested service (when non-empty and staged), otherwise
// every non-empty service in the peeked working state.
func exportServices(service staging.Service, state *staging.State) []staging.Service {
	services := []staging.Service{staging.ServiceParam, staging.ServiceSecret}
	if service != "" {
		services = []staging.Service{service}
	}

	var result []staging.Service

	for _, svc := range services {
		if !state.ExtractService(svc).IsEmpty() {
			result = append(result, svc)
		}
	}

	return result
}

// confirmExportOverwrite prompts (or refuses) before overwriting existing export
// files. It is a plain overwrite confirmation, NOT a merge: export always writes
// wholesale. --yes / --force skip it; a non-TTY without --yes is refused.
func confirmExportOverwrite(cmd *cli.Command, paths []string, stdin *bufio.Reader) (proceed bool, err error) {
	if cmd.Bool(flagYes) {
		return true, nil
	}

	var existing []string

	for _, p := range paths {
		if _, statErr := os.Stat(p); statErr == nil {
			existing = append(existing, p)
		}
	}

	if len(existing) == 0 {
		return true, nil
	}

	// With --passphrase-stdin, stdin carries the passphrase, not an interactive
	// answer: prompting here would consume the passphrase line as the y/N reply
	// and silently cancel (#471). Likewise a non-TTY stderr or a piped stdin has
	// no interactive answer to read. Require --yes explicitly in all these cases,
	// so a scripted overwrite fails loudly instead of no-op'ing at exit 0 or
	// swallowing a piped data line.
	if cmd.Bool(flagPassphraseStdin) ||
		!terminal.IsTerminalWriter(cmd.Root().ErrWriter) ||
		!terminal.IsTerminalReader(cmd.Root().Reader) {
		return false, fmt.Errorf(
			"export file(s) already exist: %v; re-run with --yes to overwrite",
			existing,
		)
	}

	prompter := &confirm.Prompter{
		Stdin:     cmd.Root().Reader,
		Stdout:    cmd.Root().Writer,
		Stderr:    cmd.Root().ErrWriter,
		BufReader: stdin,
	}

	output.Warning(cmd.Root().ErrWriter, "Export file(s) already exist and will be overwritten: %v", existing)

	return prompter.Confirm("Overwrite?", false)
}

// exportAction builds the action for the export commands. dest is the single
// target file for a service-specific export (service != "") or the destination
// directory for a global export (service == "").
func exportAction(service staging.Service, resolver staging.ScopeResolver) func(context.Context, *cli.Command) error {
	return func(ctx context.Context, cmd *cli.Command) error {
		if cmd.Args().Len() < 1 {
			if service != "" {
				return errors.New("usage: export <file>")
			}

			return errors.New("usage: export <dir>")
		}

		dest := cmd.Args().First()

		resolved, err := resolveScope(ctx, resolver)
		if err != nil {
			return err
		}

		scope := resolved.Scope

		working, err := file.NewWorkingStore(scope)
		if err != nil {
			return fmt.Errorf("failed to create staging store: %w", err)
		}

		// Peek the working area (keep=true) so we can (a) short-circuit an empty
		// export before prompting for a passphrase and (b) confirm overwriting only
		// the files we are actually going to write.
		peek, err := working.Drain(ctx, "", true)
		if err != nil {
			return fmt.Errorf("failed to read the working staging area: %w", err)
		}

		services := exportServices(service, peek)
		if len(services) == 0 {
			output.Info(cmd.Root().Writer, "No staged changes to export.")

			return nil
		}

		pathFor := func(svc staging.Service) string {
			if service != "" {
				return dest
			}

			return filepath.Join(dest, string(svc)+".json")
		}

		targetPaths := lo.Map(services, func(svc staging.Service, _ int) string {
			return pathFor(svc)
		})

		// Share one buffered stdin reader across the overwrite confirmation and the
		// passphrase prompt so consecutive reads over piped stdin don't
		// double-buffer and drop bytes.
		stdin := bufio.NewReader(cmd.Root().Reader)

		proceed, err := confirmExportOverwrite(cmd, targetPaths, stdin)
		if err != nil {
			return err
		}

		if !proceed {
			output.Info(cmd.Root().Writer, "Operation cancelled.")

			return nil
		}

		pass, cancelled, err := exportPassphrase(cmd, stdin)
		if err != nil {
			return err
		}

		if cancelled {
			return nil
		}

		uc := &usestaging.ExportUseCase{
			Working: working,
			Target: &exportEnvelopeTarget{
				scope:      scope,
				passphrase: pass,
				pathFor:    pathFor,
			},
		}

		notCleared := false

		_, err = uc.Execute(ctx, usestaging.ExportInput{Service: service, Keep: cmd.Bool("keep")})
		if err != nil {
			if errors.Is(err, usestaging.ErrNothingToExport) {
				output.Info(cmd.Root().Writer, "No staged changes to export.")

				return nil
			}

			// A non-fatal error means the export files were written but clearing the
			// working area failed; warn, and do not claim that it is empty.
			var expErr *usestaging.ExportError
			if errors.As(err, &expErr) && expErr.NonFatal {
				output.Warning(cmd.Root().ErrWriter, "%v", err)

				notCleared = true
			} else {
				return err
			}
		}

		encrypted := pass != ""
		kept := cmd.Bool("keep")

		switch {
		case notCleared:
			output.Warning(cmd.Root().ErrWriter, "Exported, but some or all of the changes are still staged. A later apply writes them.")
		case encrypted && kept:
			output.Success(cmd.Root().Writer, "Staged changes exported (encrypted, kept in the working staging area)")
		case encrypted:
			output.Success(cmd.Root().Writer, "Staged changes exported (encrypted) and cleared from the working staging area")
		case kept:
			output.Success(cmd.Root().Writer, "Staged changes exported (kept in the working staging area)")
		default:
			output.Success(cmd.Root().Writer, "Staged changes exported and cleared from the working staging area")
		}

		if !encrypted {
			output.Warn(cmd.Root().ErrWriter, "Secrets are stored as plain text.")
		}

		return nil
	}
}
