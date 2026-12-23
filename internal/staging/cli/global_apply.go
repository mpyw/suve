// The all-service (cross-service) stage commands form one namespace with
// global.go, which holds their shared config and store gathering.
//declscope:namespace global

package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/samber/lo"
	"github.com/urfave/cli/v3"

	"github.com/mpyw/suve/internal/cli/confirm"
	"github.com/mpyw/suve/internal/cli/output"
	"github.com/mpyw/suve/internal/staging"
	stagingusecase "github.com/mpyw/suve/internal/usecase/staging"
)

// globalApplyRunner applies the staged changes of every service of one provider
// through the GlobalApplyUseCase and reports the results, each line prefixed
// with its service name.
type globalApplyRunner struct {
	useCase *stagingusecase.GlobalApplyUseCase
	// providerLabel is the human-readable provider name (e.g. "AWS").
	providerLabel   string
	stdout          io.Writer
	stderr          io.Writer
	ignoreConflicts bool
}

// NewGlobalApplyCommand creates the provider-wide `stage apply` command.
func NewGlobalApplyCommand(gcfg GlobalConfig) *cli.Command {
	return &cli.Command{
		Name:    "apply",
		Aliases: []string{"push"},
		Usage:   "Apply all staged changes",
		Description: fmt.Sprintf(`Apply all staged changes to the %s services.

After successful apply, the staged changes are cleared.

Use '%s status' to view all staged changes before applying.

CONFLICT DETECTION:
   Before applying, suve checks for conflicts to prevent lost updates:
   - For new resources: checks if someone else created it after staging
   - For existing resources: checks if it was modified after staging
   Use --ignore-conflicts to force apply despite conflicts.

EXAMPLES:
   %s apply                      Apply all staged changes (with confirmation)
   %s apply --yes                Apply without confirmation
   %s apply --ignore-conflicts   Apply even if conflicts detected`,
			gcfg.ProviderLabel, gcfg.CommandPath, gcfg.CommandPath, gcfg.CommandPath, gcfg.CommandPath),
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  flagYes,
				Usage: usageSkipConfirm,
			},
			&cli.BoolFlag{
				Name:  "ignore-conflicts",
				Usage: fmt.Sprintf("Apply even if %s was modified after staging", gcfg.ProviderLabel),
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return globalApplyAction(ctx, cmd, gcfg, globalWorkingStore)
		},
	}
}

// globalApplyUseCase builds the all-service apply over every configured service
// that has staged changes, plus the distinct confirmation targets and the total
// staged count. A provider client is initialized only for those services.
func globalApplyUseCase(
	ctx context.Context, gcfg GlobalConfig, resolve globalStoreResolver,
) (useCase *stagingusecase.GlobalApplyUseCase, targets []string, totalStaged int, err error) {
	services, err := gatherGlobalServices(ctx, gcfg.Services, resolve)
	if err != nil {
		return nil, nil, 0, err
	}

	useCase = &stagingusecase.GlobalApplyUseCase{}

	for _, svc := range globalStagedServices(services) {
		strategy, err := svc.spec.Factory(ctx)
		if err != nil {
			return nil, nil, 0, err
		}

		totalStaged += svc.staged
		targets = append(targets, svc.target)
		useCase.Services = append(useCase.Services, &stagingusecase.ApplyUseCase{
			Strategy:    strategy,
			Store:       svc.store,
			StrategyFor: applyStrategyFor(ctx, svc.spec.StrategyForNamespace),
		})
	}

	// Services sharing one scope (AWS) have the same target: list it once.
	return useCase, lo.Uniq(targets), totalStaged, nil
}

func globalApplyAction(ctx context.Context, cmd *cli.Command, gcfg GlobalConfig, resolve globalStoreResolver) error {
	useCase, targets, totalStaged, err := globalApplyUseCase(ctx, gcfg, resolve)
	if err != nil {
		return err
	}

	if totalStaged == 0 {
		output.Info(cmd.Root().Writer, "No changes staged.")

		return nil
	}

	// Confirm apply (once, across all services).
	prompter := &confirm.Prompter{
		Stdin:  cmd.Root().Reader,
		Stdout: cmd.Root().Writer,
		Stderr: cmd.Root().ErrWriter,
		Target: strings.Join(targets, ", "),
	}

	message := fmt.Sprintf("Apply %d staged change(s) to %s?", totalStaged, gcfg.ProviderLabel)

	confirmed, err := prompter.Confirm(message, cmd.Bool(flagYes))
	if err != nil {
		return err
	}

	if !confirmed {
		return nil
	}

	r := &globalApplyRunner{
		useCase:         useCase,
		providerLabel:   gcfg.ProviderLabel,
		stdout:          cmd.Root().Writer,
		stderr:          cmd.Root().ErrWriter,
		ignoreConflicts: cmd.Bool("ignore-conflicts"),
	}

	return r.run(ctx)
}

// run applies every service's staged changes and reports the results: value
// changes service by service, then tag changes service by service, each in the
// usecase's (name, namespace) order.
func (r *globalApplyRunner) run(ctx context.Context) error {
	result, err := r.useCase.Execute(ctx, stagingusecase.GlobalApplyInput{IgnoreConflicts: r.ignoreConflicts})
	if result == nil {
		return err
	}

	if len(result.Conflicts) > 0 {
		for _, c := range result.Conflicts {
			output.Warning(r.stderr, "conflict detected for %s (%s): %s",
				c.Key.Label(), c.ServiceName, applyConflictReason(c.ApplyConflict, r.providerLabel))
		}

		force := " (use --ignore-conflicts to force)"
		if lo.EveryBy(result.Conflicts, func(c stagingusecase.GlobalApplyConflict) bool { return c.Hint() != "" }) {
			force = "" // It would not help
		}

		return fmt.Errorf("apply rejected: %d conflict(s) detected%s", len(result.Conflicts), force)
	}

	for _, svc := range result.Services {
		if len(svc.EntryResults) > 0 {
			output.Info(r.stdout, "Applying %s...", svc.ServiceName)
			r.printEntryResults(svc)
		}
	}

	for _, svc := range result.Services {
		if len(svc.TagResults) > 0 {
			output.Info(r.stdout, "Applying %s tags...", svc.ServiceName)
			r.printTagResults(svc)
		}
	}

	return err
}

func (r *globalApplyRunner) printEntryResults(svc *stagingusecase.ApplyOutput) {
	for _, entry := range svc.EntryResults {
		label := staging.EntryKey{Name: entry.Name, Namespace: entry.Namespace}.Label()

		if entry.Error != nil {
			output.Failed(r.stderr, svc.ServiceName+": "+label, entry.Error)

			continue
		}

		switch entry.Status {
		case stagingusecase.ApplyResultCreated:
			output.Success(r.stdout, "%s: Created %s", svc.ServiceName, label)
		case stagingusecase.ApplyResultUpdated:
			output.Success(r.stdout, "%s: Updated %s", svc.ServiceName, label)
		case stagingusecase.ApplyResultDeleted:
			output.Success(r.stdout, "%s: Deleted %s", svc.ServiceName, label)
		case stagingusecase.ApplyResultFailed:
			// Unreachable: a Failed status always carries an Error (handled above).
		}

		if entry.UnstageError != nil {
			output.Warning(r.stderr, "failed to clear staging for %s: %v", label, entry.UnstageError)
		}
	}
}

func (r *globalApplyRunner) printTagResults(svc *stagingusecase.ApplyOutput) {
	for _, tag := range svc.TagResults {
		label := staging.EntryKey{Name: tag.Name, Namespace: tag.Namespace}.Label()

		if tag.Error != nil {
			output.Failed(r.stderr, svc.ServiceName+": "+label+" (tags)", tag.Error)

			continue
		}

		output.Success(r.stdout, "%s: Tagged %s%s", svc.ServiceName, label, formatTagApplySummary(tag))

		if tag.UnstageError != nil {
			output.Warning(r.stderr, "failed to clear staging for %s tags: %v", label, tag.UnstageError)
		}
	}
}
