package secret

import (
	"context"
	"errors"
	"io"

	"github.com/urfave/cli/v3"

	azureinternal "github.com/mpyw/suve/internal/cli/commands/azure/internal"
	"github.com/mpyw/suve/internal/cli/confirm"
	"github.com/mpyw/suve/internal/cli/output"
	"github.com/mpyw/suve/internal/cli/valueinput"
	"github.com/mpyw/suve/internal/usecase/secret"
)

// updateRunner executes the update command.
type updateRunner struct {
	useCase *secret.UpdateUseCase
	stdout  io.Writer
	stderr  io.Writer
}

// updateOptions holds the options for the update command.
type updateOptions struct {
	name  string
	value string
}

// updateCommand returns the Azure Key Vault update command.
//
//declscope:shared // command.go registers it
func updateCommand() *cli.Command {
	return azureinternal.WithNoKeepTagsFlag(&cli.Command{
		Name:      "update",
		Usage:     "Update a secret value",
		ArgsUsage: "<name> [<value>]",
		Description: `Update the value of an existing secret by adding a new version.

The new version becomes the current one; prior versions remain accessible by id.
In Key Vault, tags and the content type belong to a version. suve copies them to
the new one. Use --no-keep-tags to write it without them.
Use 'suve azure secret create' to create a new secret.

The value may be given as a positional argument, read from stdin with
--value-stdin (so it never appears in argv/ps or shell history), or, when
omitted, typed into $EDITOR.

EXAMPLES:
  suve azure secret update my-api-key "new-value"       Add a new version
  suve azure secret update --yes my-api-key "new-value" Update without confirmation
  printf '%s' "$V" | suve azure secret update --yes my-key --value-stdin  Read value from stdin
  suve azure secret update my-key                       Type value into $EDITOR`,
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "yes",
				Usage: "Skip confirmation prompt",
			},
			valueinput.ValueStdinFlag(),
		},
		Action: updateAction,
	})
}

func updateAction(ctx context.Context, cmd *cli.Command) error {
	args := cmd.Args()
	if args.Len() < 1 {
		return errors.New("usage: suve azure secret update <name> [<value>]")
	}

	name := args.Get(0)
	skipConfirm := cmd.Bool("yes")

	newValue, proceed, err := valueinput.ResolveValue(ctx, valueinput.ValueSource{
		FromStdin: cmd.Bool(valueinput.FlagValueStdin),
		HasArg:    args.Len() >= 2, //nolint:mnd // arg 0 is the name, arg 1 is the optional value
		Arg:       args.Get(1),
		Stdin:     valueinput.ValueStdin(cmd),
		// Without --yes we prompt for confirmation on the same stdin below;
		// reading the value from stdin would leave nothing for that prompt.
		ConfirmRequired: !skipConfirm,
	})
	if err != nil {
		return err
	}

	if !proceed {
		output.Info(cmd.Root().Writer, "Empty value, nothing to update.")

		return nil
	}

	store, err := azureinternal.KeyVaultStore(ctx)
	if err != nil {
		return err
	}

	// Without the permission to read values, or when the current version is disabled,
	// the store can still copy the tags, or write without them (--no-keep-tags).
	uc := &secret.UpdateUseCase{Store: store, WriteUnreadable: true}

	if !skipConfirm {
		currentValue, _ := uc.GetCurrentValue(ctx, name)
		if currentValue != "" {
			diff := output.Diff(cmd.Root().ErrWriter, name+" (current)", name+" (new)", currentValue, newValue)
			if diff != "" {
				output.Println(cmd.Root().ErrWriter, diff)
			}
		}

		prompter := &confirm.Prompter{
			Stdin:  valueinput.ValueStdin(cmd),
			Stdout: cmd.Root().Writer,
			Stderr: cmd.Root().ErrWriter,
			Target: azureinternal.KeyVaultConfirmTarget(ctx),
		}

		confirmed, cerr := prompter.ConfirmAction("Update secret", name, false)
		if cerr != nil {
			return cerr
		}

		if !confirmed {
			return nil
		}
	}

	r := &updateRunner{
		useCase: uc,
		stdout:  cmd.Root().Writer,
		stderr:  cmd.Root().ErrWriter,
	}

	return r.run(ctx, updateOptions{name: name, value: newValue})
}

// run executes the update command.
func (r *updateRunner) run(ctx context.Context, opts updateOptions) error {
	result, err := r.useCase.Execute(ctx, secret.UpdateInput{Name: opts.name, Value: opts.value})
	if err != nil {
		return err
	}

	output.Success(r.stdout, "Updated secret %s (version: %s)", result.Name, result.Version)

	return nil
}
