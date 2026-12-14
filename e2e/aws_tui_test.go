//go:build e2e

// One TUI suite split by provider; the files share the TUI driving helpers.
//declscope:namespace tui

//nolint:paralleltest,dogsled,gosec // E2E tests: sequential execution, ignored cleanup output, G101 false positive
package e2e_test

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	teatest "github.com/charmbracelet/x/exp/teatest/v2"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cmdparam "github.com/mpyw/suve/internal/cli/commands/aws/param"
	cmdsecret "github.com/mpyw/suve/internal/cli/commands/aws/secret"
	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/tui"
)

// =============================================================================
// TUI E2E Tests (AWS / localstack)
//
// These tests drive the real TUI App — the same model internal/tui/run.go
// builds at launch, wired to registry-backed provider stores — through teatest
// against localstack. They exercise the full read/write data path
// (data source → usecase → provider store → emulator), not mocks, mirroring how
// the CLI e2e suites build real stores. This is the AWS/localstack foundation
// for #676; Google Cloud and Azure TUI e2e are left as follow-ups.
//
// The suite reuses the AWS localstack harness from aws_test.go (setupAWSEnv,
// newAWSStore) and the closed-network compose runner from compose.test.yaml, which
// sets SUVE_STAGING_KEY so the staging store never blocks on an OS keychain.
// =============================================================================

// tuiTermWidth/tuiTermHeight match the TUI's own two-pane golden size: the
// browser needs ≥110 columns to render the list and detail panes side by side.
const (
	tuiTermWidth  = 120
	tuiTermHeight = 34

	// tuiWaitTimeout bounds each async gate. Localstack round-trips (list, get,
	// apply) go over the compose network, so it is generous relative to the
	// in-process unit teatest waits.
	tuiWaitTimeout = 15 * time.Second
)

// awsTUIScope is the localstack AWS scope every TUI e2e launches with. It
// matches newAWSStore()'s scope (account 000000000000, region us-east-1) so the
// TUI's registry-resolved stores and staging bucket line up with what the test
// seeds via the CLI and the staging store.
func awsTUIScope() provider.Scope {
	return provider.AWSScope("000000000000", "us-east-1")
}

// newTUIModel builds the real TUI model for the launched service tab, wired to
// registry-backed stores pointed at localstack (via setupAWSEnv's AWS_ENDPOINT_URL).
func newTUIModel(t *testing.T, service string) tea.Model {
	t.Helper()

	model, err := tui.NewE2EModel(t.Context(), awsTUIScope(), service)
	require.NoError(t, err, "building the TUI model must succeed for a resolvable AWS scope")

	return model
}

// tuiKeyRune builds a printable key press (matches the tui package's own helper).
func tuiKeyRune(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }

// waitForTUIScreen gates on marker appearing in the RENDERED visible screen, so
// navigation keys are only sent once the awaited async frame has rendered. It
// renders the accumulated output through a cell-grid emulator rather than matching
// the raw stream: CI emits incremental cell-updates that can split a marker across
// cursor-positioned writes, so a raw bytes.Contains misses text the user plainly
// sees (the same flake the internal/tui waitFor fixes).
func waitForTUIScreen(t *testing.T, tm *teatest.TestModel, marker string) {
	t.Helper()

	teatest.WaitFor(t, tm.Output(), func(b []byte) bool {
		return strings.Contains(renderTUIScreen(t, b), marker)
	}, teatest.WithDuration(tuiWaitTimeout), teatest.WithCheckInterval(50*time.Millisecond))
}

// finalTUIScreen quits the program and returns the settled final model's screen,
// rendered through the cell-grid emulator so the returned string is the plain
// visible screen (no interspersed styling that could split a marker mid-phrase).
// Rendering the settled View — not the live diff-frame stream — is what makes the
// assertion deterministic (the tui package's golden harness uses the same
// discipline for the same reason).
func finalTUIScreen(t *testing.T, tm *teatest.TestModel) string {
	t.Helper()

	tm.Send(tuiKeyRune('q'))

	fm := tm.FinalModel(t, teatest.WithFinalTimeout(5*time.Second))

	vm, ok := fm.(interface{ View() tea.View })
	require.True(t, ok, "final model must render a tea.View")

	return renderTUIScreen(t, []byte(vm.View().Content))
}

// TestTUIAWS_ParamBrowse seeds two SSM parameters and drives the TUI param
// browser: it launches, lists the real entries, and shows the selected entry's
// detail (name, value, type) over the real read path. The seeded params are
// String type — plaintext on the value-type axis — so their values render
// unmasked in the detail pane (no masking-policy concern).
func TestTUIAWS_ParamBrowse(t *testing.T) {
	setupAWSEnv(t)

	const (
		alphaName  = "/suve-e2e-tui/alpha"
		bravoName  = "/suve-e2e-tui/bravo"
		alphaValue = "alpha-value-1"
		bravoValue = "bravo-value-2"
	)

	for _, name := range []string{alphaName, bravoName} {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", name)
	}

	t.Cleanup(func() {
		for _, name := range []string{alphaName, bravoName} {
			_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", name)
		}
	})

	_, _, err := runCommand(t, cmdparam.CreateCommand(), alphaName, alphaValue)
	require.NoError(t, err)
	_, _, err = runCommand(t, cmdparam.CreateCommand(), bravoName, bravoValue)
	require.NoError(t, err)

	tm := teatest.NewTestModel(t, newTUIModel(t, string(staging.ServiceParam)),
		teatest.WithInitialTermSize(tuiTermWidth, tuiTermHeight))

	// Gate on the async list landing (alpha is listed), then filter to this test's
	// shared "/suve-e2e-tui/" prefix: localstack may hold other params (e.g. the
	// CLI suite's under `mise e2e-aws`, or leftovers of a run that skipped its
	// t.Cleanup deletes), and one of them could otherwise take the default
	// selection. Within the filtered list alpha sorts before bravo, so it
	// is selected. Let the filter's reselection detail load settle so alpha's value
	// has landed in the settled model the final screen renders (a gate on the value
	// cannot close this window: the reload may re-render the same content, which
	// the terminal's cell diffing emits no new bytes for).
	waitForTUIScreen(t, tm, alphaName)
	filterTUIBrowser(t, tm, "/suve-e2e-tui/")
	settleTUIReload()

	screen := finalTUIScreen(t, tm)

	assert.Contains(t, screen, alphaName, "the param browser lists the first seeded entry")
	assert.Contains(t, screen, bravoName, "the param browser lists the second seeded entry")
	assert.Contains(t, screen, alphaValue,
		"the detail pane shows the selected String param's value over the real read path")
	assert.Contains(t, screen, "String", "the detail pane shows the entry's value type")
}

// TestTUIAWS_SecretBrowse seeds a Secrets Manager secret and drives the TUI
// secret browser: it lists the real secret and, on the explicit-reveal surface
// (the `x` key, GUI parity), fetches and shows the secret value from localstack.
// The value is masked until that explicit reveal.
func TestTUIAWS_SecretBrowse(t *testing.T) {
	setupAWSEnv(t)

	const (
		secretName  = "suve-e2e-tui/token"
		secretValue = "s3cr3t-token-value"
	)

	_, _, _ = runCommand(t, cmdsecret.DeleteCommand(), "--yes", "--force", secretName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdsecret.DeleteCommand(), "--yes", "--force", secretName)
	})

	_, _, err := runCommand(t, cmdsecret.CreateCommand(), secretName, secretValue)
	require.NoError(t, err)

	tm := teatest.NewTestModel(t, newTUIModel(t, string(staging.ServiceSecret)),
		teatest.WithInitialTermSize(tuiTermWidth, tuiTermHeight))

	// Gate on the async list landing, isolate this test's secret so it is the
	// selected row (other secrets in localstack would otherwise take the default
	// selection and the reveal would fetch theirs), and let the filter's
	// reselection detail load settle. Then explicitly reveal the value with `x`
	// and wait for the async fetch+reveal to render the value before capturing —
	// the reveal triggers a fresh emulator read, so gating on the list alone
	// would race the masked → revealed transition.
	waitForTUIScreen(t, tm, secretName)
	filterTUIBrowser(t, tm, "suve-e2e-tui/token")
	settleTUIReload()
	tm.Send(tuiKeyRune('x'))
	waitForTUIScreen(t, tm, secretValue)

	screen := finalTUIScreen(t, tm)

	assert.Contains(t, screen, secretName, "the secret browser lists the seeded secret")
	assert.Contains(t, screen, secretValue,
		"pressing x explicitly reveals the secret value fetched from the emulator")
}

// TestTUIAWS_StageApply exercises the browse → stage → apply loop end-to-end: a
// param is pre-staged for update through the shared staging store, then the TUI
// applies it via the Staging tab's apply-all dialog. The applied value is
// verified through the CLI show path, proving the write reached localstack
// through the real TUI apply path.
func TestTUIAWS_StageApply(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	const (
		paramName   = "/suve-e2e-tui-apply/param"
		originalVal = "original-value"
		stagedVal   = "applied-via-tui"
	)

	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, originalVal)
	require.NoError(t, err)

	// Pre-stage an update through the same staging store the TUI reads (matched
	// scope), mirroring the CLI staging e2e's seeding.
	store := newAWSStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam,
		staging.EntryKey{Name: paramName}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     lo.ToPtr(stagedVal),
			StagedAt:  time.Now(),
		}))

	tm := teatest.NewTestModel(t, newTUIModel(t, string(staging.ServiceParam)),
		teatest.WithInitialTermSize(tuiTermWidth, tuiTermHeight))

	// Jump to the Staging tab (global key "3") and wait for the staged entry.
	tm.Send(tuiKeyRune('3'))
	waitForTUIScreen(t, tm, paramName)

	// Open the apply-all confirmation dialog ("A"), then focus the Apply action
	// (Down) and confirm (Enter) — the same choreography the apply-dialog golden
	// drives.
	tm.Send(tuiKeyRune('A'))
	waitForTUIScreen(t, tm, "Ignore conflicts")

	tm.Send(tea.KeyPressMsg{Code: tea.KeyDown})
	tm.Send(tea.KeyPressMsg{Code: tea.KeyEnter})

	// The results view reports the applied entry — the apply has committed to the
	// emulator by the time this status renders.
	waitForTUIScreen(t, tm, "updated")

	// Quit the program directly: the results dialog captures input first (`q`
	// would go to the dialog, not the shell), and the assertion below is the
	// CLI-verified side effect, not a final screen.
	require.NoError(t, tm.Quit())
	tm.WaitFinished(t, teatest.WithFinalTimeout(5*time.Second))

	// The staged update must have reached localstack through the TUI apply path.
	stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
	require.NoError(t, err)
	assert.Equal(t, stagedVal, stdout, "the TUI apply wrote the staged value to the emulator")
}

// TestTUIAWS_StageApplyAllRejectsOnConflict pins #982 against localstack: a
// staged param update whose remote changed after staging and a conflict-free
// staged secret update. The Staging tab's apply-all ("A") with Ignore conflicts
// off must reject the whole apply, like the CLI's all-service `stage apply`:
// the secret is neither written nor unstaged.
func TestTUIAWS_StageApplyAllRejectsOnConflict(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	const (
		paramName   = "/suve-e2e-tui-apply-all/param"
		secretName  = "suve-e2e-tui-apply-all/secret"
		originalVal = "original-value"
		stagedVal   = "must-not-be-applied"
	)

	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	_, _, _ = runCommand(t, cmdsecret.DeleteCommand(), "--yes", "--force", secretName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
		_, _, _ = runCommand(t, cmdsecret.DeleteCommand(), "--yes", "--force", secretName)
	})

	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, originalVal)
	require.NoError(t, err)
	_, _, err = runCommand(t, cmdsecret.CreateCommand(), secretName, originalVal)
	require.NoError(t, err)

	// The param's staged base predates its creation, so its remote "changed
	// after staging" (a conflict). The secret update carries no base, so it is
	// never a conflict.
	base := time.Now().Add(-time.Hour)
	store := newAWSStore()
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceParam,
		staging.EntryKey{Name: paramName}, staging.Entry{
			Operation:      staging.OperationUpdate,
			Value:          lo.ToPtr(stagedVal),
			StagedAt:       time.Now(),
			BaseModifiedAt: &base,
		}))
	require.NoError(t, store.StageEntry(t.Context(), staging.ServiceSecret,
		staging.EntryKey{Name: secretName}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     lo.ToPtr(stagedVal),
			StagedAt:  time.Now(),
		}))

	tm := teatest.NewTestModel(t, newTUIModel(t, string(staging.ServiceParam)),
		teatest.WithInitialTermSize(tuiTermWidth, tuiTermHeight))

	tm.Send(tuiKeyRune('3'))
	waitForTUIScreen(t, tm, secretName)

	tm.Send(tuiKeyRune('A'))
	waitForTUIScreen(t, tm, "Ignore conflicts")

	tm.Send(tea.KeyPressMsg{Code: tea.KeyDown})
	tm.Send(tea.KeyPressMsg{Code: tea.KeyEnter})

	waitForTUIScreen(t, tm, "conflict: "+paramName)

	require.NoError(t, tm.Quit())
	tm.WaitFinished(t, teatest.WithFinalTimeout(5*time.Second))

	stdout, _, err := runCommand(t, cmdsecret.ShowCommand(), "--raw", secretName)
	require.NoError(t, err)
	assert.Equal(t, originalVal, stdout, "the conflict-free secret is not applied")

	stdout, _, err = runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
	require.NoError(t, err)
	assert.Equal(t, originalVal, stdout, "the conflicting param is not applied")

	_, err = store.GetEntry(t.Context(), staging.ServiceSecret, staging.EntryKey{Name: secretName})
	require.NoError(t, err, "the secret update stays staged")
}

// NOTE: the entry-form Ctrl+E / Ctrl+A key fix is covered at the unit layer
// (internal/tui/dialogs: TestFormKeyMap_MultilineBindings and
// TestEntryForm_ValueReadlineMotions), where the huh form's Update is synchronous.
// A teatest e2e cannot drive it reliably: teatest.Send is asynchronous, so a Tab
// that changes field focus races the keystrokes typed immediately after it (the
// first char lands in the previous field), which is why the TUI e2e suite drives
// browser navigation and pre-seeded staging — never multi-field form typing.
