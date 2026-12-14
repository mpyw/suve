//go:build e2e

// One AWS suite split by service; it shares aws_test.go's namespace.
//declscope:namespace aws

//nolint:paralleltest,dogsled // E2E tests: sequential execution, ignored cleanup output
package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/cli/commands/aws"
	cmdparam "github.com/mpyw/suve/internal/cli/commands/aws/param"
	"github.com/mpyw/suve/internal/staging"
	stgcli "github.com/mpyw/suve/internal/staging/cli"
)

// =============================================================================
// SSM Parameter Store Basic Commands Tests
// =============================================================================

// TestAWSParam_FullWorkflow tests the complete SSM Parameter Store workflow:
// create → show → show --raw → update → log → diff → list → delete → verify deletion.
func TestAWSParam_FullWorkflow(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-test/basic/param"

	// Cleanup: delete parameter if it exists (ignore errors)
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// 1. Create parameter
	t.Run("create", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "initial-value")
		require.NoError(t, err)
		t.Logf("create output: %s", stdout)
	})

	// 2. Show parameter
	t.Run("show", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "initial-value")
		assert.Contains(t, stdout, paramName)
		t.Logf("show output: %s", stdout)
	})

	// 3. Show --raw (raw output without trailing newline)
	t.Run("show-raw", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
		require.NoError(t, err)
		assert.Equal(t, "initial-value", stdout)
	})

	// 4. Update parameter
	t.Run("update", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "updated-value")
		require.NoError(t, err)
	})

	// 5. Log (basic)
	t.Run("log", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.LogCommand(), paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "Version 1")
		assert.Contains(t, stdout, "Version 2")
		t.Logf("log output: %s", stdout)
	})

	// 6. Log with options
	t.Run("log-with-options", func(t *testing.T) {
		// --oneline format: "VERSION  DATE  VALUE"
		stdout, _, err := runCommand(t, cmdparam.LogCommand(), "--oneline", paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "1")
		assert.Contains(t, stdout, "2")
		t.Logf("log --oneline output: %s", stdout)

		// -n 1 (limit) - shows only most recent
		stdout, _, err = runCommand(t, cmdparam.LogCommand(), "-n", "1", paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "current") // Most recent has "(current)"
		t.Logf("log -n 1 output: %s", stdout)

		// --reverse - oldest first
		stdout, _, err = runCommand(t, cmdparam.LogCommand(), "--reverse", paramName)
		require.NoError(t, err)
		// First entry should be Version 1 when reversed
		lines := strings.Split(strings.TrimSpace(stdout), "\n")
		assert.Contains(t, lines[0], "1")
		t.Logf("log --reverse output: %s", stdout)

		// -p (patch)
		stdout, _, err = runCommand(t, cmdparam.LogCommand(), "-p", paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "-initial-value")
		assert.Contains(t, stdout, "+updated-value")
		t.Logf("log -p output: %s", stdout)
	})

	// 7. Diff - Compare version 1 with version 2
	t.Run("diff", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.DiffCommand(), paramName+"#1", paramName+"#2")
		require.NoError(t, err)
		assert.Contains(t, stdout, "-initial-value")
		assert.Contains(t, stdout, "+updated-value")
		t.Logf("diff output: %s", stdout)
	})

	// 8. Diff with single arg (compare with current)
	t.Run("diff-single-arg", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.DiffCommand(), paramName+"#1")
		require.NoError(t, err)
		assert.Contains(t, stdout, "-initial-value")
		assert.Contains(t, stdout, "+updated-value")
	})

	// 9. Diff with ~SHIFT
	t.Run("diff-shift", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.DiffCommand(), paramName+"~1")
		require.NoError(t, err)
		assert.Contains(t, stdout, "-initial-value")
		assert.Contains(t, stdout, "+updated-value")
	})

	// 10. List (note: localstack may not support path filtering perfectly)
	t.Run("list", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ListCommand(), "/suve-e2e-test/basic/")
		require.NoError(t, err)
		// Localstack might return empty for path-filtered list, skip assertion if empty
		if stdout != "" {
			assert.Contains(t, stdout, paramName)
		}

		t.Logf("list output: %s", stdout)
	})

	// 11. Delete (with -y to skip confirmation)
	t.Run("delete", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
		require.NoError(t, err)
	})

	// 12. Verify deletion
	t.Run("verify-deleted", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.ShowCommand(), paramName)
		assert.Error(t, err, "expected error after deletion")
	})
}

// TestAWSParam_VersionSpecifiers tests SSM Parameter Store version specifier syntax.
func TestAWSParam_VersionSpecifiers(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-test/version/param"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create 3 versions
	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "v1")
	require.NoError(t, err)
	_, _, err = runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "v2")
	require.NoError(t, err)
	_, _, err = runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "v3")
	require.NoError(t, err)

	// Test #VERSION
	t.Run("version-number", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName+"#1")
		require.NoError(t, err)
		assert.Equal(t, "v1", stdout)

		stdout, _, err = runCommand(t, cmdparam.ShowCommand(), "--raw", paramName+"#2")
		require.NoError(t, err)
		assert.Equal(t, "v2", stdout)
	})

	// Test ~SHIFT
	t.Run("shift", func(t *testing.T) {
		// ~1 = 1 version ago
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName+"~1")
		require.NoError(t, err)
		assert.Equal(t, "v2", stdout)

		// ~2 = 2 versions ago
		stdout, _, err = runCommand(t, cmdparam.ShowCommand(), "--raw", paramName+"~2")
		require.NoError(t, err)
		assert.Equal(t, "v1", stdout)

		// ~ alone = ~1
		stdout, _, err = runCommand(t, cmdparam.ShowCommand(), "--raw", paramName+"~")
		require.NoError(t, err)
		assert.Equal(t, "v2", stdout)

		// ~~ = ~1~1 = ~2
		stdout, _, err = runCommand(t, cmdparam.ShowCommand(), "--raw", paramName+"~~")
		require.NoError(t, err)
		assert.Equal(t, "v1", stdout)
	})

	// Test #VERSION~SHIFT combination
	t.Run("version-and-shift", func(t *testing.T) {
		// #3~1 = version 3, then 1 back = version 2
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName+"#3~1")
		require.NoError(t, err)
		assert.Equal(t, "v2", stdout)
	})
}

// TestAWSParam_ParseJSONFlag tests the --parse-json/-j flag for formatting.
func TestAWSParam_ParseJSONFlag(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-test/json/param"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create with JSON value
	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, `{"b":2,"a":1}`)
	require.NoError(t, err)
	_, _, err = runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, `{"c":3,"b":2,"a":1}`)
	require.NoError(t, err)

	// Test diff with -j flag (should format and sort keys)
	t.Run("diff-json", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.DiffCommand(), "-j", paramName+"#1", paramName+"#2")
		require.NoError(t, err)
		// Keys should be sorted alphabetically in the formatted output
		assert.Contains(t, stdout, `"a"`)
		assert.Contains(t, stdout, `"b"`)
		assert.Contains(t, stdout, `"c"`)
		t.Logf("diff -j output: %s", stdout)
	})

	// Test log with -p -j flags
	t.Run("log-patch-json", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.LogCommand(), "-p", "-j", paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, `"a"`)
		t.Logf("log -p -j output: %s", stdout)
	})
}

// =============================================================================
// SSM Parameter Store Staging Workflow Tests
// =============================================================================

// TestAWSParam_StagingWorkflow tests the complete SSM Parameter Store staging workflow.
func TestAWSParam_StagingWorkflow(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/workflow/param"

	// Cleanup: delete parameter if it exists
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// 1. Create initial parameter
	t.Run("setup", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "original-value")
		require.NoError(t, err)
	})

	// 2. Stage a new value (using store directly since edit requires interactive editor)
	t.Run("stage-edit", func(t *testing.T) {
		store := newAWSStore()
		err := store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: paramName}, staging.Entry{
			Operation: staging.OperationUpdate,
			Value:     lo.ToPtr("staged-value"),
			StagedAt:  time.Now(),
		})

		require.NoError(t, err)
	})

	// 3. Status - verify staged parameter is listed
	t.Run("status", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.Contains(t, stdout, paramName)
		assert.Contains(t, stdout, "M") // M = Modified (update operation)
		t.Logf("status output: %s", stdout)
	})

	// 4. Stage diff - compare staged vs current
	t.Run("stage-diff", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "diff", paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "-original-value")
		assert.Contains(t, stdout, "+staged-value")
		t.Logf("stage diff output: %s", stdout)
	})

	// 5. Push - apply staged changes (with -y to skip confirmation, --ignore-conflicts since we staged directly)
	t.Run("apply", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "apply", "--yes", "--ignore-conflicts")
		require.NoError(t, err)
		assert.Contains(t, stdout, paramName)
		t.Logf("apply output: %s", stdout)
	})

	// 6. Verify - check the value was applied
	t.Run("verify", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
		require.NoError(t, err)
		assert.Equal(t, "staged-value", stdout)
	})

	// 7. Status after apply - should be empty
	t.Run("status-after-apply", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.NotContains(t, stdout, paramName)
	})

	// 8. Stage for delete
	t.Run("stage-delete", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "delete", paramName)
		require.NoError(t, err)
	})

	// 9. Status shows delete operation
	t.Run("status-delete", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.Contains(t, stdout, paramName)
		assert.Contains(t, stdout, "D") // D = Delete
	})

	// 10. Reset - unstage the delete
	t.Run("reset", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "reset", paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "Unstaged")
		t.Logf("reset output: %s", stdout)
	})

	// 11. Status after reset - should be empty
	t.Run("status-after-reset", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.NotContains(t, stdout, paramName)
	})

	// 12. Verify parameter still exists after reset
	t.Run("verify-not-deleted", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
		require.NoError(t, err)
		assert.Equal(t, "staged-value", stdout)
	})
}

// TestAWSParam_StagingTagThenDeleteApply reproduces the #470 wedge: staging a tag
// on an existing parameter and then staging its deletion must NOT leave an
// orphan tag change. Applying must delete the parameter and finish clean rather
// than persistently failing when ApplyTags runs against the deleted resource.
func TestAWSParam_StagingTagThenDeleteApply(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/tag-delete/param"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// 1. Create the parameter.
	t.Run("setup", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "original-value")
		require.NoError(t, err)
	})

	// 2. Stage a tag against the existing parameter.
	t.Run("stage-tag", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "tag", paramName, "env=prod")
		require.NoError(t, err)
	})

	// 3. Stage the parameter for deletion - this must discard the staged tag.
	t.Run("stage-delete", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "delete", paramName)
		require.NoError(t, err)
	})

	// 4. Apply - must succeed (not wedge on the orphan tag) and delete the param.
	t.Run("apply", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "apply", "--yes", "--ignore-conflicts")
		require.NoError(t, err)
	})

	// 5. Status must be empty - nothing left staged.
	t.Run("status-after-apply", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.NotContains(t, stdout, paramName)
	})

	// 6. Parameter must be gone.
	t.Run("verify-deleted", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.ShowCommand(), paramName)
		assert.Error(t, err, "expected error after deletion")
	})
}

// TestAWSParam_StagingAdd tests staging a new parameter (create operation).
func TestAWSParam_StagingAdd(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/add/newparam"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// 1. Stage add (using store directly since add requires interactive editor)
	t.Run("stage-add", func(t *testing.T) {
		store := newAWSStore()
		err := store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: paramName}, staging.Entry{
			Operation: staging.OperationCreate,
			Value:     lo.ToPtr("new-param-value"),
			StagedAt:  time.Now(),
		})

		require.NoError(t, err)
	})

	// 2. Status shows add operation
	t.Run("status", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.Contains(t, stdout, paramName)
		assert.Contains(t, stdout, "A") // A = Add
	})

	// 3. Push to create
	t.Run("apply", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "apply", "--yes")
		require.NoError(t, err)
	})

	// 4. Verify created
	t.Run("verify", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
		require.NoError(t, err)
		assert.Equal(t, "new-param-value", stdout)
	})
}

// TestAWSParam_StagingResetWithVersion tests resetting to a specific version.
func TestAWSParam_StagingResetWithVersion(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/reset-version/param"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create parameter with multiple versions
	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "v1")
	require.NoError(t, err)
	_, _, err = runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "v2")
	require.NoError(t, err)
	_, _, err = runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "v3")
	require.NoError(t, err)

	// 1. Reset with version spec (restore old version to staging)
	t.Run("reset-with-version", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "reset", paramName+"#1")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Restored")
		t.Logf("reset with version output: %s", stdout)
	})

	// 2. Status shows staged value
	t.Run("status", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.Contains(t, stdout, paramName)
	})

	// 3. Verify staged value is from version 1
	t.Run("verify-staged", func(t *testing.T) {
		store := newAWSStore()
		entry, err := store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: paramName, Namespace: ""})
		require.NoError(t, err)
		require.NotNil(t, entry.Value)
		assert.Equal(t, "v1", *entry.Value)
	})

	// 4. Push to apply (use --ignore-conflicts for robustness in test environment)
	t.Run("apply", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "apply", "--yes", "--ignore-conflicts")
		require.NoError(t, err)
	})

	// 5. Verify reverted
	t.Run("verify-reverted", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
		require.NoError(t, err)
		assert.Equal(t, "v1", stdout)
	})
}

// TestAWSParam_StagingResetAll tests resetting all staged changes.
func TestAWSParam_StagingResetAll(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	param1 := "/suve-e2e-staging/reset-all/param1"
	param2 := "/suve-e2e-staging/reset-all/param2"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", param1)
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", param2)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", param1)
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", param2)
	})

	// Create parameters
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), param1, "value1")
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), param2, "value2")

	// Stage both
	store := newAWSStore()
	_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: param1}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     lo.ToPtr("staged1"),
		StagedAt:  time.Now(),
	})

	_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: param2}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     lo.ToPtr("staged2"),
		StagedAt:  time.Now(),
	})

	// Verify both staged
	t.Run("verify-staged", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.Contains(t, stdout, param1)
		assert.Contains(t, stdout, param2)
	})

	// Reset all
	t.Run("reset-all", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "reset", "--all")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Unstaged")
		t.Logf("reset --all output: %s", stdout)
	})

	// Verify empty
	t.Run("verify-empty", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.NotContains(t, stdout, param1)
		assert.NotContains(t, stdout, param2)
	})
}

// TestAWSParam_StagingApplySingle tests applying a single parameter.
func TestAWSParam_StagingApplySingle(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	param1 := "/suve-e2e-staging/apply-single/param1"
	param2 := "/suve-e2e-staging/apply-single/param2"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", param1)
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", param2)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", param1)
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", param2)
	})

	// Create parameters
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), param1, "original1")
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), param2, "original2")

	// Stage both
	store := newAWSStore()
	_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: param1}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     lo.ToPtr("staged1"),
		StagedAt:  time.Now(),
	})

	_ = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: param2}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     lo.ToPtr("staged2"),
		StagedAt:  time.Now(),
	})

	// Push only param1 (use --ignore-conflicts since we staged without original version)
	t.Run("apply-single", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "apply", "--yes", "--ignore-conflicts", param1)
		require.NoError(t, err)
	})

	// Verify param1 updated, param2 still staged
	t.Run("verify", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", param1)
		require.NoError(t, err)
		assert.Equal(t, "staged1", stdout)

		stdout, _, err = runCommand(t, cmdparam.ShowCommand(), "--raw", param2)
		require.NoError(t, err)
		assert.Equal(t, "original2", stdout) // Not applied yet

		// param2 should still be staged
		stdout, _, err = runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.NotContains(t, stdout, param1) // Already applied
		assert.Contains(t, stdout, param2)    // Still staged
	})
}

// =============================================================================
// Edge Cases and Error Handling Tests
// =============================================================================

// TestAWSParam_ErrorCases tests various error scenarios.
func TestAWSParam_ErrorCases(t *testing.T) {
	setupAWSEnv(t)

	// Show non-existent parameter
	t.Run("show-nonexistent", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.ShowCommand(), "/nonexistent/param/12345")
		assert.Error(t, err)
	})

	// Cat non-existent parameter
	t.Run("cat-nonexistent", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", "/nonexistent/param/12345")
		assert.Error(t, err)
	})

	// Delete non-existent parameter
	t.Run("delete-nonexistent", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.DeleteCommand(), "--yes", "/nonexistent/param/12345")
		assert.Error(t, err)
	})

	// Invalid version specifier
	t.Run("invalid-version", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", "/param#abc")
		assert.Error(t, err)
	})

	// Missing required args
	t.Run("missing-args-create", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.CreateCommand())
		assert.Error(t, err)
	})

	t.Run("missing-args-show", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.ShowCommand())
		assert.Error(t, err)
	})
}

// =============================================================================
// Special Scenarios
// =============================================================================

// TestAWSParam_SpecialCharactersInValue tests values with special characters.
func TestAWSParam_SpecialCharactersInValue(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-test/special/param"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	testCases := []struct {
		name  string
		value string
	}{
		{"newlines", "line1\nline2\nline3"},
		{"tabs", "col1\tcol2\tcol3"},
		{"unicode", "Hello 世界 🌍"},
		{"json", `{"key": "value", "nested": {"a": 1}}`},
		{"quotes", `"double" and 'single' quotes`},
		{"backslashes", `path\to\file`},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Ensure clean state before each test case
			_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
			_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, tc.value)
			require.NoError(t, err)

			stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
			require.NoError(t, err)
			assert.Equal(t, tc.value, stdout)
		})
	}
}

// TestAWSParam_LongValue tests handling of long parameter values.
func TestAWSParam_LongValue(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-test/long/param"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create a long value (SSM Parameter Store limit is 4KB for standard, 8KB for advanced)
	longValue := strings.Repeat("a", 4000)

	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, longValue)
	require.NoError(t, err)

	stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
	require.NoError(t, err)
	assert.Equal(t, longValue, stdout)
}

// =============================================================================
// Staging CLI Commands Tests (add/edit via CLI)
// =============================================================================

// TestAWSParam_StagingAddViaCLI tests the stage add command via CLI (with value argument).
func TestAWSParam_StagingAddViaCLI(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/add-cli/param"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// 1. Stage add via CLI (with value argument - no editor needed)
	t.Run("add-via-cli", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "add", paramName, "cli-staged-value")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Staged")
		t.Logf("stage add output: %s", stdout)
	})

	// 2. Verify status shows add operation
	t.Run("status", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.Contains(t, stdout, paramName)
		assert.Contains(t, stdout, "A") // A = Add
	})

	// 3. Push to create
	t.Run("apply", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "apply", "--yes")
		require.NoError(t, err)
	})

	// 4. Verify created
	t.Run("verify", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
		require.NoError(t, err)
		assert.Equal(t, "cli-staged-value", stdout)
	})
}

// TestAWSParam_StagingReEditKeepsDescription covers #990: re-staging an edit
// without --description keeps the description staged by an earlier edit.
func TestAWSParam_StagingReEditKeepsDescription(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/re-edit-description/param"

	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "v0")
	require.NoError(t, err)

	_, _, err = runSubCommand(t, aws.StageParamCommand(), "edit", "--description", "staged description", paramName, "v1")
	require.NoError(t, err)

	_, _, err = runSubCommand(t, aws.StageParamCommand(), "edit", paramName, "v2")
	require.NoError(t, err)

	entry, err := newAWSStore().GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: paramName})
	require.NoError(t, err)
	assert.Equal(t, "v2", lo.FromPtr(entry.Value))
	assert.Equal(t, "staged description", lo.FromPtr(entry.Description))
}

// TestAWSParam_StagingDiffVanishedDiscardsTags covers #997: when a staged
// update's parameter is deleted out of band, stage diff auto-unstages the
// update together with its staged tags, so the next apply does not fail on a
// tag change for a missing parameter.
func TestAWSParam_StagingDiffVanishedDiscardsTags(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/diff-vanished-tags/param"

	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "v0")
	require.NoError(t, err)

	_, _, err = runSubCommand(t, aws.StageParamCommand(), "edit", paramName, "v1")
	require.NoError(t, err)

	_, _, err = runSubCommand(t, aws.StageParamCommand(), "tag", paramName, "env=test")
	require.NoError(t, err)

	// Delete the parameter out of band.
	_, _, err = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	require.NoError(t, err)

	_, _, err = runSubCommand(t, aws.StageParamCommand(), "diff")
	require.NoError(t, err)

	store := newAWSStore()
	_, err = store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: paramName})
	require.ErrorIs(t, err, staging.ErrNotStaged)
	_, err = store.GetTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: paramName})
	require.ErrorIs(t, err, staging.ErrNotStaged)

	stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "apply", "--yes")
	require.NoError(t, err)
	assert.Contains(t, stdout, "No Parameter Store changes staged.")
}

// TestAWSParam_StagingDiffVanishedDiscardsTagOnly pins #1055: a tag-only change
// (no staged entry) on a parameter deleted out of band is discarded by stage
// diff, so the next stage apply has no failing tag apply left.
func TestAWSParam_StagingDiffVanishedDiscardsTagOnly(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/diff-vanished-tag-only/param"

	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "v0")
	require.NoError(t, err)

	_, _, err = runSubCommand(t, aws.StageParamCommand(), "tag", paramName, "env=test")
	require.NoError(t, err)

	// Delete the parameter out of band.
	_, _, err = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	require.NoError(t, err)

	_, _, err = runSubCommand(t, aws.StageParamCommand(), "diff")
	require.NoError(t, err)

	_, err = newAWSStore().GetTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: paramName})
	require.ErrorIs(t, err, staging.ErrNotStaged)

	stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "apply", "--yes")
	require.NoError(t, err)
	assert.Contains(t, stdout, "No Parameter Store changes staged.")
}

// TestAWSParam_StagingAddWithOptions tests stage add with description and stage tag for tags.
func TestAWSParam_StagingAddWithOptions(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/add-options/param"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Stage add with description
	t.Run("add-with-description", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "add",
			"--description", "Test description",
			paramName, "value-with-options")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Staged")
		t.Logf("stage add with options output: %s", stdout)
	})

	// Stage tags separately
	t.Run("add-tags", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "tag",
			paramName, "env=test", "owner=e2e")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Staged")
		t.Logf("stage tag output: %s", stdout)
	})

	// Verify service-specific status shows tag changes
	t.Run("service-status-shows-tags", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.Contains(t, stdout, "T")         // T = Tag change marker
		assert.Contains(t, stdout, "+2 tag(s)") // Two tags being added
		t.Logf("service status output: %s", stdout)
	})

	// Verify global status shows tag changes
	t.Run("global-status-shows-tags", func(t *testing.T) {
		stdout, _, err := runCommand(t, stgcli.NewGlobalStatusCommand(awsStageGlobalConfig()))
		require.NoError(t, err)
		assert.Contains(t, stdout, "T")         // T = Tag change marker
		assert.Contains(t, stdout, "+2 tag(s)") // Two tags being added
		t.Logf("global status output: %s", stdout)
	})

	// Verify staged entry has options
	t.Run("verify-staged-options", func(t *testing.T) {
		store := newAWSStore()

		// Verify entry
		entry, err := store.GetEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: paramName, Namespace: ""})
		require.NoError(t, err)
		require.NotNil(t, entry.Value)
		assert.Equal(t, "value-with-options", *entry.Value)
		require.NotNil(t, entry.Description)
		assert.Equal(t, "Test description", *entry.Description)

		// Verify tags (now stored separately)
		tagEntry, err := store.GetTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: paramName})
		require.NoError(t, err)
		assert.Equal(t, "test", tagEntry.Add["env"])
		assert.Equal(t, "e2e", tagEntry.Add["owner"])
	})

	// Push and verify
	t.Run("apply-and-verify", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "apply", "--yes")
		require.NoError(t, err)

		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
		require.NoError(t, err)
		assert.Equal(t, "value-with-options", stdout)
	})
}

// TestAWSParam_StagingEditViaCLI tests re-adding (editing) a staged value via CLI.
func TestAWSParam_StagingEditViaCLI(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/edit-cli/param"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// 1. Stage add first
	t.Run("stage-add", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "add", paramName, "initial-value")
		require.NoError(t, err)
	})

	// 2. Re-add (edit) the staged value
	t.Run("re-add-edit", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "add", paramName, "edited-value")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Staged")
		t.Logf("re-add output: %s", stdout)
	})

	// 3. Push and verify
	t.Run("apply-and-verify", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "apply", "--yes")
		require.NoError(t, err)

		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
		require.NoError(t, err)
		assert.Equal(t, "edited-value", stdout)
	})
}

// TestAWSParam_StagingDiffViaCLI tests the stage diff command via CLI for various operations.
func TestAWSParam_StagingDiffViaCLI(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/diff-cli/param"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// 1. Stage add and check diff
	t.Run("diff-for-create", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "add", paramName, "new-value")
		require.NoError(t, err)

		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "diff", paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "+new-value")
		t.Logf("diff output for create: %s", stdout)
	})

	// 2. Push and setup for update
	t.Run("apply-and-setup", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "apply", "--yes")
		require.NoError(t, err)
	})

	// 3. Stage delete and check diff
	t.Run("diff-for-delete", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "delete", paramName)
		require.NoError(t, err)

		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "diff", paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "-new-value")
		t.Logf("diff output for delete: %s", stdout)
	})
}

// TestAWSParam_GlobalDiffWithJSON tests global diff with JSON formatting.
func TestAWSParam_GlobalDiffWithJSON(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-global/json-diff/param"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create param with JSON value
	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, `{"a":1}`)
	require.NoError(t, err)

	// Stage update with different JSON
	store := newAWSStore()
	err = store.StageEntry(t.Context(), staging.ServiceParam, staging.EntryKey{Name: paramName}, staging.Entry{
		Operation: staging.OperationUpdate,
		Value:     lo.ToPtr(`{"a":1,"b":2}`),
		StagedAt:  time.Now(),
	})

	require.NoError(t, err)

	// Check diff with -j flag (--parse-json)
	stdout, _, err := runCommand(t, stgcli.NewGlobalDiffCommand(awsStageGlobalConfig()), "-j")
	require.NoError(t, err)
	t.Logf("global diff -j output: %s", stdout)
	// Should have formatted JSON
	assert.Contains(t, stdout, "a")
}

// TestAWSParam_OutputOption tests --output=json option on various commands.
func TestAWSParam_OutputOption(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-output/param"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create param
	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "test-value")
	require.NoError(t, err)

	// Update to create version 2
	_, _, err = runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "updated-value")
	require.NoError(t, err)

	t.Run("show --output=json", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--output=json", paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, `"name"`)
		assert.Contains(t, stdout, `"version"`)
		assert.Contains(t, stdout, `"value"`)
		assert.Contains(t, stdout, "updated-value")
		t.Logf("show --output=json: %s", stdout)
	})

	t.Run("list --output=json", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ListCommand(), "--output=json", "/suve-e2e-output")
		require.NoError(t, err)
		assert.Contains(t, stdout, `"name"`)
		assert.Contains(t, stdout, paramName)
		t.Logf("list --output=json: %s", stdout)
	})

	t.Run("list --output=json --show", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ListCommand(), "--output=json", "--show", "/suve-e2e-output")
		require.NoError(t, err)
		assert.Contains(t, stdout, `"name"`)
		assert.Contains(t, stdout, `"value"`)
		assert.Contains(t, stdout, "updated-value")
		t.Logf("list --output=json --show: %s", stdout)
	})

	t.Run("log --output=json", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.LogCommand(), "--output=json", paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, `"version"`)
		assert.Contains(t, stdout, `"value"`)
		t.Logf("log --output=json: %s", stdout)
	})

	t.Run("diff --output=json", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.DiffCommand(), "--output=json", paramName+"#1", paramName+"#2")
		require.NoError(t, err)
		assert.Contains(t, stdout, `"oldVersion"`)
		assert.Contains(t, stdout, `"newVersion"`)
		assert.Contains(t, stdout, `"identical"`)
		t.Logf("diff --output=json: %s", stdout)
	})
}

// TestAWSParam_FilterOption tests --filter option on list command.
func TestAWSParam_FilterOption(t *testing.T) {
	setupAWSEnv(t)

	prefix := "/suve-e2e-filter"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", prefix+"/foo")
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", prefix+"/bar")
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", prefix+"/baz")
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", prefix+"/foo")
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", prefix+"/bar")
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", prefix+"/baz")
	})

	// Create params
	_, _, err := runCommand(t, cmdparam.CreateCommand(), prefix+"/foo", "foo-val")
	require.NoError(t, err)
	_, _, err = runCommand(t, cmdparam.CreateCommand(), prefix+"/bar", "bar-val")
	require.NoError(t, err)
	_, _, err = runCommand(t, cmdparam.CreateCommand(), prefix+"/baz", "baz-val")
	require.NoError(t, err)

	t.Run("filter ba", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ListCommand(), "--filter", "ba", prefix)
		require.NoError(t, err)
		assert.Contains(t, stdout, prefix+"/bar")
		assert.Contains(t, stdout, prefix+"/baz")
		assert.NotContains(t, stdout, prefix+"/foo")
		t.Logf("list --filter ba: %s", stdout)
	})

	t.Run("filter regex", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ListCommand(), "--filter", "ba.$", prefix)
		require.NoError(t, err)
		assert.Contains(t, stdout, prefix+"/bar")
		assert.Contains(t, stdout, prefix+"/baz")
		assert.NotContains(t, stdout, prefix+"/foo")
	})
}

// TestAWSParam_ShowOption tests --show option on list command.
func TestAWSParam_ShowOption(t *testing.T) {
	setupAWSEnv(t)

	prefix := "/suve-e2e-show"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", prefix+"/param1")
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", prefix+"/param2")
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", prefix+"/param1")
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", prefix+"/param2")
	})

	// Create params
	_, _, err := runCommand(t, cmdparam.CreateCommand(), prefix+"/param1", "value1")
	require.NoError(t, err)
	_, _, err = runCommand(t, cmdparam.CreateCommand(), prefix+"/param2", "value2")
	require.NoError(t, err)

	t.Run("list without --show", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ListCommand(), prefix)
		require.NoError(t, err)
		assert.Contains(t, stdout, prefix+"/param1")
		assert.Contains(t, stdout, prefix+"/param2")
		// Without --show, values should not be present
		assert.NotContains(t, stdout, "value1")
		assert.NotContains(t, stdout, "value2")
	})

	t.Run("list with --show", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ListCommand(), "--show", prefix)
		require.NoError(t, err)
		assert.Contains(t, stdout, prefix+"/param1")
		assert.Contains(t, stdout, prefix+"/param2")
		// With --show, values should be present
		assert.Contains(t, stdout, "value1")
		assert.Contains(t, stdout, "value2")
		t.Logf("list --show: %s", stdout)
	})
}

// =============================================================================
// Resource Existence Check Tests
// =============================================================================

// TestAWSParam_StagingAddExistingResourceFails tests that adding an existing resource fails.
func TestAWSParam_StagingAddExistingResourceFails(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/add-existing/param"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create the parameter first
	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "existing-value")
	require.NoError(t, err)

	// Try to stage add - should fail because resource already exists
	t.Run("add-existing-fails", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "add", paramName, "new-value")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "already exists")
		t.Logf("expected error: %v", err)
	})
}

// TestAWSParam_StagingDeleteNonExistingResourceFails tests that deleting a non-existing resource fails.
func TestAWSParam_StagingDeleteNonExistingResourceFails(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/delete-nonexisting/param-does-not-exist"

	// Ensure parameter doesn't exist
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)

	// Try to stage delete - should fail because resource doesn't exist
	t.Run("delete-nonexisting-fails", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "delete", paramName)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
		t.Logf("expected error: %v", err)
	})
}

// TestAWSParam_StagingTagNonExistingResourceFails tests that tagging a non-existing resource fails.
func TestAWSParam_StagingTagNonExistingResourceFails(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/tag-nonexisting/param-does-not-exist"

	// Ensure parameter doesn't exist
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)

	// Try to stage tag - should fail because resource doesn't exist
	t.Run("tag-nonexisting-fails", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "tag", paramName, "env=test")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
		t.Logf("expected error: %v", err)
	})
}

// TestAWSParam_StagingUntagNonExistingResourceFails tests that untagging a non-existing resource fails.
func TestAWSParam_StagingUntagNonExistingResourceFails(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/untag-nonexisting/param-does-not-exist"

	// Ensure parameter doesn't exist
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)

	// Try to stage untag - should fail because resource doesn't exist
	t.Run("untag-nonexisting-fails", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "untag", paramName, "env")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
		t.Logf("expected error: %v", err)
	})
}

// TestAWSParam_StagingDeleteStagedCreateSucceeds tests that deleting a staged CREATE unstages it.
func TestAWSParam_StagingDeleteStagedCreateSucceeds(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/delete-staged-create/param"

	// Ensure parameter doesn't exist
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Stage add first
	t.Run("stage-add", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "add", paramName, "new-value")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Staged")
	})

	// Verify it's staged
	t.Run("verify-staged", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.Contains(t, stdout, paramName)
		assert.Contains(t, stdout, "A") // A = Add
	})

	// Delete the staged CREATE - should unstage it
	t.Run("delete-staged-create", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "delete", paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "Unstaged") // Should say "Unstaged" not "Staged for deletion"
		t.Logf("delete staged create output: %s", stdout)
	})

	// Verify it's no longer staged
	t.Run("verify-unstaged", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.NotContains(t, stdout, paramName)
	})
}

// TestAWSParam_StagingTagStagedCreateSucceeds tests that tagging a staged CREATE succeeds.
func TestAWSParam_StagingTagStagedCreateSucceeds(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-staging/tag-staged-create/param"

	// Ensure parameter doesn't exist
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Stage add first
	t.Run("stage-add", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "add", paramName, "new-value")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Staged")
	})

	// Tag the staged CREATE - should succeed
	t.Run("tag-staged-create", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "tag", paramName, "env=test")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Staged")
		t.Logf("tag staged create output: %s", stdout)
	})

	// Verify both entry and tag are staged
	t.Run("verify-staged-with-tags", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.Contains(t, stdout, paramName)
		assert.Contains(t, stdout, "A") // A = Add
		assert.Contains(t, stdout, "T") // T = Tag change
	})

	// Apply and verify
	t.Run("apply-and-verify", func(t *testing.T) {
		_, _, err := runSubCommand(t, aws.StageParamCommand(), "apply", "--yes")
		require.NoError(t, err)

		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "new-value")
		assert.Contains(t, stdout, "env: test")
	})
}

// =============================================================================
// Tag/Untag Command Tests
// =============================================================================

// TestAWSParam_TagAndUntag tests the param tag and untag commands.
func TestAWSParam_TagAndUntag(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-tag/test-param"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create parameter first
	t.Run("create", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "test-value")
		require.NoError(t, err)
	})

	// Add tags
	t.Run("tag", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.TagCommand(), paramName, "env=test", "team=suve")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Tagged")
		t.Logf("tag output: %s", stdout)
	})

	// Verify tags are added
	t.Run("verify-tags", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "env: test")
		assert.Contains(t, stdout, "team: suve")
	})

	// Remove one tag
	t.Run("untag", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.UntagCommand(), paramName, "team")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Untagged")
		t.Logf("untag output: %s", stdout)
	})

	// Verify tag is removed
	t.Run("verify-untag", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "env: test")
		assert.NotContains(t, stdout, "team: suve")
	})
}

// TestAWSParam_TagInvalidFormat tests error handling for invalid tag formats.
func TestAWSParam_TagInvalidFormat(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-tag/invalid-format"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create parameter first
	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "test-value")
	require.NoError(t, err)

	// Try to add invalid tag format
	t.Run("invalid-format", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.TagCommand(), paramName, "invalid-tag-no-equals")
		require.Error(t, err)
		t.Logf("expected error: %v", err)
	})
}

// TestAWSParam_TagNonExistent tests tagging a non-existent parameter.
func TestAWSParam_TagNonExistent(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-tag/non-existent"

	// Ensure it doesn't exist
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)

	// Try to tag non-existent parameter
	_, _, err := runCommand(t, cmdparam.TagCommand(), paramName, "env=test")
	require.Error(t, err)
	t.Logf("expected error: %v", err)
}

// TestAWSParam_UntagNonExistent tests untagging a non-existent parameter.
func TestAWSParam_UntagNonExistent(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-untag/non-existent"

	// Ensure it doesn't exist
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)

	// Try to untag non-existent parameter
	_, _, err := runCommand(t, cmdparam.UntagCommand(), paramName, "env")
	require.Error(t, err)
	t.Logf("expected error: %v", err)
}

// =============================================================================
// Update Command Edge Cases
// =============================================================================

// TestAWSParam_UpdateWithType tests param update with --type flag.
func TestAWSParam_UpdateWithType(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-update/type-test"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create parameter first
	t.Run("create", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "initial-value")
		require.NoError(t, err)
	})

	// Update with type change to SecureString
	t.Run("update-secure", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.UpdateCommand(), "--yes", "--secure", paramName, "secure-value")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Updated")
	})

	// Verify the type changed
	t.Run("verify-secure", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "SecureString")
	})

	// Update with explicit type StringList
	t.Run("update-stringlist", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.UpdateCommand(), "--yes", "--type", "StringList", paramName, "item1,item2,item3")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Updated")
	})
}

// TestAWSParam_UpdatePreservesTypeWhenUnspecified verifies that a value-only
// update (no --type/--secure) keeps the parameter's existing type instead of
// silently downgrading a SecureString to String (see #738).
func TestAWSParam_UpdatePreservesTypeWhenUnspecified(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-update/preserve-type-test"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create as SecureString.
	t.Run("create-secure", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.CreateCommand(), "--secure", paramName, "secret-v1")
		require.NoError(t, err)
	})

	t.Run("verify-created-secure", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "SecureString")
	})

	// Update the value only, with neither --secure nor --type.
	t.Run("update-value-only", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "secret-v2")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Updated")
	})

	// The type must still be SecureString across the new version.
	t.Run("verify-still-secure", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "SecureString")
		assert.NotContains(t, stdout, "Type: String")
	})
}

// TestAWSParam_UpdateConflictingFlags tests error handling for conflicting flags.
func TestAWSParam_UpdateConflictingFlags(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-update/conflicting-flags"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create parameter first
	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "initial-value")
	require.NoError(t, err)

	// Try to use both --secure and --type
	t.Run("secure-and-type-conflict", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.UpdateCommand(), "--yes", "--secure", "--type", "String", paramName, "new-value")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot use --secure with --type")
	})
}

// TestAWSParam_UpdateWithDescription tests param update with description.
func TestAWSParam_UpdateWithDescription(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-update/description-test"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create parameter first
	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "initial-value")
	require.NoError(t, err)

	// Update with description
	t.Run("update-with-description", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.UpdateCommand(), "--yes", "--description", "Updated description", paramName, "new-value")
		require.NoError(t, err)
		assert.Contains(t, stdout, "Updated")
	})
}

// TestAWSParam_UpdateNonExistent tests updating a non-existent parameter.
func TestAWSParam_UpdateNonExistent(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-update/non-existent"

	// Ensure it doesn't exist
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)

	// Try to update non-existent parameter
	_, _, err := runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "new-value")
	assert.Error(t, err)
}

// TestAWSParam_UpdateMissingArgs tests error handling for missing arguments.
func TestAWSParam_UpdateMissingArgs(t *testing.T) {
	setupAWSEnv(t)

	// No arguments at all
	t.Run("no-args", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.UpdateCommand())
		assert.Error(t, err)
	})

	// Only name, no value: with a non-interactive stdin the editor fallback must
	// NOT be launched (it would hang); it must fail fast with an actionable error.
	t.Run("no-value", func(t *testing.T) {
		_, _, err := runCommandWithStdin(t, cmdparam.UpdateCommand(), strings.NewReader(""), "/test/param")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "value is required")
	})
}

// =============================================================================
// Log Command Edge Cases
// =============================================================================

// TestAWSParam_LogWithNumber tests param log with --number flag.
func TestAWSParam_LogWithNumber(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-log/num-flag-test"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create parameter with multiple versions
	stdout, stderr, err := runCommand(t, cmdparam.CreateCommand(), paramName, "first-value")
	t.Logf("create: stdout=%s, stderr=%s, err=%v", stdout, stderr, err)
	require.NoError(t, err)

	stdout, stderr, err = runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "second-value")
	t.Logf("update: stdout=%s, stderr=%s, err=%v", stdout, stderr, err)
	require.NoError(t, err)

	// Get full log to verify versions
	stdout, _, err = runCommand(t, cmdparam.LogCommand(), paramName)
	require.NoError(t, err)
	t.Logf("full log: %s", stdout)

	// Get log with -n 1 (only most recent)
	stdout, _, err = runCommand(t, cmdparam.LogCommand(), "-n", "1", paramName)
	require.NoError(t, err)
	t.Logf("log -n 1: %s", stdout)
	// Should only have 1 version entry
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	versionCount := 0

	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "Version") {
			versionCount++
		}
	}

	assert.Equal(t, 1, versionCount)
}

// TestAWSParam_LogNonExistent tests log for non-existent parameter.
func TestAWSParam_LogNonExistent(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-log/non-existent"

	// Ensure it doesn't exist
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)

	// Try to get log
	_, _, err := runCommand(t, cmdparam.LogCommand(), paramName)
	assert.Error(t, err)
}

// TestAWSParam_LogWithFormat tests param log with different output formats.
func TestAWSParam_LogWithFormat(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-log/format-test"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create parameter
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), paramName, "test-value")

	// Test JSON format
	t.Run("json-format", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.LogCommand(), "--output", "json", paramName)
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(strings.TrimSpace(stdout), "[") || strings.HasPrefix(strings.TrimSpace(stdout), "{"))
	})

	// Test text format (default)
	t.Run("text-format", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.LogCommand(), paramName)
		require.NoError(t, err)
		// Log output format is "Version N" not "Version:"
		assert.Contains(t, stdout, "Version")
		assert.Contains(t, stdout, "Date:")
	})
}

// TestAWSParam_LogWithPatch tests param log with --patch flag.
func TestAWSParam_LogWithPatch(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-log/patch-test"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create and update to have multiple versions
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), paramName, "initial-value")
	_, _, _ = runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "updated-value")

	// Test with patch flag
	t.Run("with-patch", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.LogCommand(), "-p", paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "Version")
		// Patch output should show diff-like content
		hasDiffContent := strings.Contains(stdout, "+") ||
			strings.Contains(stdout, "-") ||
			strings.Contains(stdout, "initial-value") ||
			strings.Contains(stdout, "updated-value")
		assert.True(t, hasDiffContent)
	})
}

// TestAWSParam_LogWithOneline tests param log with --oneline flag.
func TestAWSParam_LogWithOneline(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-log/oneline-test"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create parameter
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), paramName, "test-value")

	// Test with oneline flag
	t.Run("with-oneline", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.LogCommand(), "--oneline", paramName)
		require.NoError(t, err)
		// Oneline format should be compact
		assert.NotEmpty(t, stdout)
	})

	// Test with oneline and max-value-length
	t.Run("with-oneline-maxlen", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.LogCommand(), "--oneline", "--max-value-length", "5", paramName)
		require.NoError(t, err)
		assert.NotEmpty(t, stdout)
	})
}

// TestAWSParam_LogWithReverse tests param log with --reverse flag.
func TestAWSParam_LogWithReverse(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-log/reverse-test"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create and update to have multiple versions
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), paramName, "v1")
	_, _, _ = runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "v2")
	_, _, _ = runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "v3")

	// Test with reverse flag
	t.Run("with-reverse", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.LogCommand(), "--reverse", paramName)
		require.NoError(t, err)
		// In reverse mode, should still show versions
		assert.Contains(t, stdout, "Version")
	})
}

// TestAWSParam_LogFlagWarnings tests param log warning messages for conflicting flags.
func TestAWSParam_LogFlagWarnings(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-log/warnings-test"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create parameter
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), paramName, "test-value")

	// Test --parse-json without --patch (should warn)
	t.Run("parse-json-without-patch", func(t *testing.T) {
		stdout, stderr, err := runCommand(t, cmdparam.LogCommand(), "--parse-json", paramName)
		require.NoError(t, err)
		assert.NotEmpty(t, stdout)
		// Should have a warning on stderr about --parse-json having no effect
		t.Logf("stderr: %s", stderr)
	})

	// Test --oneline with --patch (should warn)
	t.Run("oneline-with-patch", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.LogCommand(), "--oneline", "-p", paramName)
		require.NoError(t, err)
		// Command should succeed even with conflicting flags
	})

	// Test --output=json with --patch (should warn)
	t.Run("json-with-patch", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.LogCommand(), "--output", "json", "-p", paramName)
		require.NoError(t, err)
		// JSON output should still work
		assert.True(t, strings.HasPrefix(strings.TrimSpace(stdout), "[") || strings.HasPrefix(strings.TrimSpace(stdout), "{"))
	})

	// Test --output=json with --oneline (should warn)
	t.Run("json-with-oneline", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.LogCommand(), "--output", "json", "--oneline", paramName)
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(strings.TrimSpace(stdout), "[") || strings.HasPrefix(strings.TrimSpace(stdout), "{"))
	})
}

// TestAWSParam_LogWithParseJson tests param log with --parse-json flag.
func TestAWSParam_LogWithParseJson(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-log/parsejson-test"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create with JSON value
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), paramName, `{"key": "value1"}`)
	_, _, _ = runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, `{"key": "value2"}`)

	// Test with --parse-json and -p
	t.Run("parse-json-with-patch", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.LogCommand(), "-p", "--parse-json", paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "key")
	})
}

// =============================================================================
// Diff Command Edge Cases
// =============================================================================

// TestAWSParam_DiffVersions tests param diff between specific versions.
func TestAWSParam_DiffVersions(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-diff/versions-test"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create and update parameter
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), paramName, "version1-value")
	_, _, _ = runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "version2-value")
	_, _, _ = runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "version3-value")

	// Diff between version 1 and version 3
	t.Run("diff-v1-v3", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.DiffCommand(), paramName+"#1", paramName+"#3")
		require.NoError(t, err)
		assert.Contains(t, stdout, "version1-value")
		assert.Contains(t, stdout, "version3-value")
	})

	// Diff with shift notation
	t.Run("diff-shift", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.DiffCommand(), paramName+"~1", paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "version2-value")
		assert.Contains(t, stdout, "version3-value")
	})
}

// TestAWSParam_DiffNonExistent tests diff for non-existent parameter.
func TestAWSParam_DiffNonExistent(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-diff/non-existent"

	// Ensure it doesn't exist
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)

	// Try to diff
	_, _, err := runCommand(t, cmdparam.DiffCommand(), paramName)
	assert.Error(t, err)
}

// TestAWSParam_DiffNoChanges tests diff when there are no changes.
func TestAWSParam_DiffNoChanges(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-diff/no-changes"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create parameter
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), paramName, "same-value")
	_, _, _ = runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "same-value")

	// Diff should show no changes (or be empty)
	stdout, _, err := runCommand(t, cmdparam.DiffCommand(), paramName+"~1", paramName)
	require.NoError(t, err)
	// When values are the same, diff might be empty or show no diff
	t.Logf("diff output: %s", stdout)
}

// =============================================================================
// Show Command Edge Cases
// =============================================================================

// TestAWSParam_ShowRaw tests param show with --raw flag.
func TestAWSParam_ShowRaw(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-show/raw-test"
	paramValue := "raw-value-with-special-chars\ttab\nnewline"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create parameter with special characters
	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, paramValue)
	require.NoError(t, err)

	// Show raw (just the value)
	t.Run("raw", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
		require.NoError(t, err)
		// Raw output should be just the value
		assert.Equal(t, paramValue, strings.TrimSuffix(stdout, "\n"))
	})

	// Show without raw (formatted)
	t.Run("formatted", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), paramName)
		require.NoError(t, err)
		// Formatted output should have metadata and the value
		assert.Contains(t, stdout, "Name:")
		assert.Contains(t, stdout, "Version:")
		assert.Contains(t, stdout, "raw-value-with-special-chars")
	})
}

// TestAWSParam_ShowWithVersion tests param show with version specifier.
func TestAWSParam_ShowWithVersion(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-show/version-test"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create and update
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), paramName, "v1")
	_, _, _ = runCommand(t, cmdparam.UpdateCommand(), "--yes", paramName, "v2")

	// Show specific version
	t.Run("show-v1", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName+"#1")
		require.NoError(t, err)
		assert.Equal(t, "v1", strings.TrimSuffix(stdout, "\n"))
	})

	// Show with shift
	t.Run("show-shift", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--raw", paramName+"~1")
		require.NoError(t, err)
		assert.Equal(t, "v1", strings.TrimSuffix(stdout, "\n"))
	})
}

// TestAWSParam_ShowNonExistent tests show for non-existent parameter.
func TestAWSParam_ShowNonExistent(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-show/non-existent"

	// Ensure it doesn't exist
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)

	// Try to show
	_, _, err := runCommand(t, cmdparam.ShowCommand(), paramName)
	assert.Error(t, err)
}

// =============================================================================
// Create Command Edge Cases
// =============================================================================

// TestAWSParam_CreateAndTag tests creating a param and adding tags after.
func TestAWSParam_CreateAndTag(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-create/and-tag"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create parameter
	stdout, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "value")
	require.NoError(t, err)
	assert.Contains(t, stdout, "Created")

	// Add tags after creation
	_, _, err = runCommand(t, cmdparam.TagCommand(), paramName, "env=test", "team=suve")
	require.NoError(t, err)

	// Verify tags
	stdout, _, err = runCommand(t, cmdparam.ShowCommand(), paramName)
	require.NoError(t, err)
	assert.Contains(t, stdout, "env: test")
	assert.Contains(t, stdout, "team: suve")
}

// TestAWSParam_CreateWithDescription tests param create with description.
func TestAWSParam_CreateWithDescription(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-create/with-description"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create with description
	stdout, _, err := runCommand(t, cmdparam.CreateCommand(), "--description", "Test parameter description", paramName, "value")
	require.NoError(t, err)
	assert.Contains(t, stdout, "Created")

	// #753: the description must round-trip back through `show` (adapter Get
	// reads it best-effort via DescribeParameters; the show presenter renders it).
	t.Run("show-renders-description", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, "Description")
		assert.Contains(t, stdout, "Test parameter description")
	})

	t.Run("show-json-includes-description", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ShowCommand(), "--output=json", paramName)
		require.NoError(t, err)
		assert.Contains(t, stdout, `"description": "Test parameter description"`)
	})
}

// TestAWSParam_CreateDuplicate tests creating a duplicate parameter.
func TestAWSParam_CreateDuplicate(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-create/duplicate"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create first
	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "value")
	require.NoError(t, err)

	// Try to create again
	_, _, err = runCommand(t, cmdparam.CreateCommand(), paramName, "value2")
	assert.Error(t, err)
}

// TestAWSParam_CreateMissingArgs tests error handling for missing arguments.
func TestAWSParam_CreateMissingArgs(t *testing.T) {
	setupAWSEnv(t)

	// No arguments at all
	t.Run("no-args", func(t *testing.T) {
		_, _, err := runCommand(t, cmdparam.CreateCommand())
		assert.Error(t, err)
	})

	// Only name, no value: with a non-interactive stdin the editor fallback must
	// NOT be launched (it would hang); it must fail fast with an actionable error.
	t.Run("no-value", func(t *testing.T) {
		_, _, err := runCommandWithStdin(t, cmdparam.CreateCommand(), strings.NewReader(""), "/test/param")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "value is required")
	})
}

// =============================================================================
// Delete Command Edge Cases
// =============================================================================

// TestAWSParam_DeleteNonExistent tests deleting a non-existent parameter.
func TestAWSParam_DeleteNonExistent(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-delete/non-existent"

	// Ensure it doesn't exist
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)

	// Try to delete (should fail since it doesn't exist)
	_, _, err := runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	assert.Error(t, err)
}

// =============================================================================
// List Command Edge Cases
// =============================================================================

// TestAWSParam_ListWithPath tests param list with specific path.
func TestAWSParam_ListWithPath(t *testing.T) {
	setupAWSEnv(t)

	basePath := "/suve-e2e-list/path-test"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", basePath+"/param1")
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", basePath+"/param2")
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", basePath+"/subdir/param3")
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", basePath+"/param1")
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", basePath+"/param2")
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", basePath+"/subdir/param3")
	})

	// Create parameters
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), basePath+"/param1", "v1")
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), basePath+"/param2", "v2")
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), basePath+"/subdir/param3", "v3")

	// List all under basePath (non-recursive)
	t.Run("list-all", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ListCommand(), basePath)
		require.NoError(t, err)
		assert.Contains(t, stdout, "param1")
		assert.Contains(t, stdout, "param2")
		// param3 is in a subdirectory, so it won't appear without --recursive
	})

	// List with recursive
	t.Run("list-recursive", func(t *testing.T) {
		stdout, _, err := runCommand(t, cmdparam.ListCommand(), "--recursive", basePath)
		require.NoError(t, err)
		assert.Contains(t, stdout, "param1")
		assert.Contains(t, stdout, "subdir/param3")
	})
}

// TestAWSParam_ListWithFilter tests param list with filter.
func TestAWSParam_ListWithFilter(t *testing.T) {
	setupAWSEnv(t)

	basePath := "/suve-e2e-list/filter-test"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", basePath+"/app-config")
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", basePath+"/db-config")
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", basePath+"/app-config")
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", basePath+"/db-config")
	})

	// Create parameters
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), basePath+"/app-config", "v1")
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), basePath+"/db-config", "v2")

	// List with filter
	stdout, _, err := runCommand(t, cmdparam.ListCommand(), "--filter", "app", basePath)
	require.NoError(t, err)
	assert.Contains(t, stdout, "app-config")
	assert.NotContains(t, stdout, "db-config")
}

// TestAWSParam_ListJSON tests param list with JSON output.
func TestAWSParam_ListJSON(t *testing.T) {
	setupAWSEnv(t)

	basePath := "/suve-e2e-list/json-test"

	// Cleanup
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", basePath+"/param1")
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", basePath+"/param1")
	})

	// Create parameter
	_, _, _ = runCommand(t, cmdparam.CreateCommand(), basePath+"/param1", "v1")

	// List with JSON format
	stdout, _, err := runCommand(t, cmdparam.ListCommand(), "--output", "json", basePath)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(strings.TrimSpace(stdout), "[") || strings.HasPrefix(strings.TrimSpace(stdout), "{"))
}

// =============================================================================
// Service-Specific Export / Import Tests
//
// These restore the round-trip coverage that the removed service-specific stash
// tests (TestAWSParam_StashPushAndPop / StashPushWithKeep / StashPopWithMerge)
// provided, expressed through `stage param export <file>` / `import <file>`.
// Each test runs against an isolated temp HOME, so the on-disk working staging
// area is empty at the start and no cross-test cleanup is required.
// =============================================================================

// TestAWSParam_ExportImport tests the service-specific export -> clear -> import
// round-trip for parameters.
func TestAWSParam_ExportImport(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-param-export-import/test"
	exportPath := filepath.Join(t.TempDir(), "param.json")

	// Stage a parameter in the working staging area.
	_, _, err := runSubCommand(t, aws.StageParamCommand(), "add", paramName, "test-value")
	require.NoError(t, err)

	// Export writes the file and clears the working area.
	t.Run("export", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "export", exportPath)
		require.NoError(t, err)
		assert.Contains(t, stdout, "exported")

		_, statErr := os.Stat(exportPath)
		require.NoError(t, statErr)
	})

	// The working area is now empty.
	t.Run("working-cleared", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.NotContains(t, stdout, paramName)
	})

	// Import restores the working area.
	t.Run("import", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "import", exportPath)
		require.NoError(t, err)
		assert.Contains(t, stdout, "imported")
	})

	t.Run("working-restored", func(t *testing.T) {
		stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
		require.NoError(t, err)
		assert.Contains(t, stdout, paramName)
	})
}

// TestAWSParam_ExportKeep tests that `export --keep` retains the working area.
func TestAWSParam_ExportKeep(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-param-export-keep/test"
	exportPath := filepath.Join(t.TempDir(), "param.json")

	_, _, err := runSubCommand(t, aws.StageParamCommand(), "add", paramName, "keep-value")
	require.NoError(t, err)

	stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "export", exportPath, "--keep")
	require.NoError(t, err)
	assert.Contains(t, stdout, "kept in the working staging area")

	// The file was written...
	_, statErr := os.Stat(exportPath)
	require.NoError(t, statErr)

	// ...and the parameter is still staged.
	stdout, _, err = runSubCommand(t, aws.StageParamCommand(), "status")
	require.NoError(t, err)
	assert.Contains(t, stdout, paramName)
}

// TestAWSParam_ImportMerge tests that `import --merge` combines the imported file
// with an existing working entry.
func TestAWSParam_ImportMerge(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName1 := "/suve-e2e-param-import-merge/param1"
	paramName2 := "/suve-e2e-param-import-merge/param2"
	exportPath := filepath.Join(t.TempDir(), "param.json")

	// Stage param1 and export it (this clears the working area).
	_, _, err := runSubCommand(t, aws.StageParamCommand(), "add", paramName1, "value1")
	require.NoError(t, err)
	_, _, err = runSubCommand(t, aws.StageParamCommand(), "export", exportPath)
	require.NoError(t, err)

	// Stage param2 in the working area.
	_, _, err = runSubCommand(t, aws.StageParamCommand(), "add", paramName2, "value2")
	require.NoError(t, err)

	// Import merges param1 back in alongside param2.
	stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "import", exportPath, "--merge")
	require.NoError(t, err)
	assert.Contains(t, stdout, "merged")

	stdout, _, err = runSubCommand(t, aws.StageParamCommand(), "status")
	require.NoError(t, err)
	assert.Contains(t, stdout, paramName1)
	assert.Contains(t, stdout, paramName2)
}

// TestAWSParam_ImportMergeDeleteDropsTags covers #1000: merging an exported
// Delete over a working Update that has staged tags keeps the Delete but drops
// the tags (with a warning), so apply deletes the parameter without then
// failing a tag apply on it.
func TestAWSParam_ImportMergeDeleteDropsTags(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-param-import-merge-delete/param"
	exportPath := filepath.Join(t.TempDir(), "param.json")

	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	_, _, err := runCommand(t, cmdparam.CreateCommand(), paramName, "v0")
	require.NoError(t, err)

	// Export a staged Delete (this clears the working area).
	_, _, err = runSubCommand(t, aws.StageParamCommand(), "delete", paramName)
	require.NoError(t, err)
	_, _, err = runSubCommand(t, aws.StageParamCommand(), "export", exportPath)
	require.NoError(t, err)

	// Working area: an Update with a staged tag on the same parameter.
	_, _, err = runSubCommand(t, aws.StageParamCommand(), "edit", paramName, "v1")
	require.NoError(t, err)
	_, _, err = runSubCommand(t, aws.StageParamCommand(), "tag", paramName, "env=test")
	require.NoError(t, err)

	_, stderr, err := runSubCommand(t, aws.StageParamCommand(), "import", exportPath, "--merge")
	require.NoError(t, err)
	assert.Contains(t, stderr, "dropped the staged tag changes of "+paramName+": it is staged for deletion")

	_, err = newAWSStore().GetTag(t.Context(), staging.ServiceParam, staging.EntryKey{Name: paramName})
	require.ErrorIs(t, err, staging.ErrNotStaged)

	stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "apply", "--yes")
	require.NoError(t, err)
	assert.Contains(t, stdout, "Deleted")
}

// TestAWSParam_ExportImportEncrypted tests a service-level encrypted round-trip via
// --passphrase-stdin: the payload is encrypted on export and decrypted with the
// same passphrase on import.
func TestAWSParam_ExportImportEncrypted(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-param-export-encrypted/test"
	exportPath := filepath.Join(t.TempDir(), "param.json")

	// Cleanup: the round-trip is proven end to end by applying to localstack.
	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	_, _, err := runSubCommand(t, aws.StageParamCommand(), "add", paramName, "secret-value")
	require.NoError(t, err)

	// Export encrypted.
	stdout, stderr, err := runSubCommandWithStdin(
		t, aws.StageParamCommand(), strings.NewReader("testpass\n"), "export", exportPath, "--passphrase-stdin",
	)
	require.NoError(t, err, "export failed: stdout=%s stderr=%s", stdout, stderr)
	assert.Contains(t, stdout, "encrypted")

	// Import back with the same passphrase.
	stdout, stderr, err = runSubCommandWithStdin(
		t, aws.StageParamCommand(), strings.NewReader("testpass\n"), "import", exportPath, "--passphrase-stdin",
	)
	require.NoError(t, err, "import failed: stdout=%s stderr=%s", stdout, stderr)
	assert.Contains(t, stdout, "imported")

	stdout, _, err = runSubCommand(t, aws.StageParamCommand(), "status")
	require.NoError(t, err)
	assert.Contains(t, stdout, paramName)

	// Prove the VALUE (not just the key) survived the encrypt -> decrypt
	// round-trip: apply the re-imported staged create and read it back.
	_, _, err = runSubCommand(t, aws.StageParamCommand(), "apply", "--yes")
	require.NoError(t, err)

	stdout, _, err = runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
	require.NoError(t, err)
	assert.Equal(t, "secret-value", strings.TrimSpace(stdout))
}

// TestAWSParam_ExportEmptyStdinPassphrase tests that --passphrase-stdin with an
// empty stdin is refused instead of writing a plaintext export and clearing the
// working area (#984).
func TestAWSParam_ExportEmptyStdinPassphrase(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-param-export-empty-passphrase/test"
	exportPath := filepath.Join(t.TempDir(), "param.json")

	_, _, err := runSubCommand(t, aws.StageParamCommand(), "add", paramName, "secret-value")
	require.NoError(t, err)

	_, _, err = runSubCommandWithStdin(
		t, aws.StageParamCommand(), strings.NewReader(""), "export", exportPath, "--passphrase-stdin",
	)
	require.ErrorContains(t, err, "empty passphrase read from stdin")

	_, statErr := os.Stat(exportPath)
	assert.True(t, os.IsNotExist(statErr), "no export file must be written")

	stdout, _, err := runSubCommand(t, aws.StageParamCommand(), "status")
	require.NoError(t, err)
	assert.Contains(t, stdout, paramName, "the working area must be kept")
}

// TestAWSParam_ImportMissingFile tests that a service-specific import of a
// non-existent file is a hard error.
func TestAWSParam_ImportMissingFile(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	_, _, err := runSubCommand(
		t, aws.StageParamCommand(), "import", filepath.Join(t.TempDir(), "does-not-exist.json"),
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

// TestAWSParam_ValueStdin proves the direct create/update commands accept the
// value from stdin (--value-stdin) instead of a positional argument, so the
// secret never lands in argv/ps or shell history (issue #478). It verifies the
// value round-trips end to end and that no positional value is required.
func TestAWSParam_ValueStdin(t *testing.T) {
	setupAWSEnv(t)

	paramName := "/suve-e2e-test/value-stdin/param"

	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	// Create with the value supplied on stdin (no positional value argument).
	t.Run("create via --value-stdin", func(t *testing.T) {
		stdin := strings.NewReader("stdin-created-value\n")
		stdout, stderr, err := runCommandWithStdin(t, cmdparam.CreateCommand(), stdin, "--secure", paramName, "--value-stdin")
		require.NoError(t, err, "create failed: stdout=%s stderr=%s", stdout, stderr)

		stdout, _, err = runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
		require.NoError(t, err)
		assert.Equal(t, "stdin-created-value", strings.TrimSpace(stdout))
	})

	// Update with the value supplied on stdin (no positional value argument).
	t.Run("update via --value-stdin", func(t *testing.T) {
		stdin := strings.NewReader("stdin-updated-value\n")
		stdout, stderr, err := runCommandWithStdin(t, cmdparam.UpdateCommand(), stdin, "--yes", "--secure", paramName, "--value-stdin")
		require.NoError(t, err, "update failed: stdout=%s stderr=%s", stdout, stderr)

		stdout, _, err = runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
		require.NoError(t, err)
		assert.Equal(t, "stdin-updated-value", strings.TrimSpace(stdout))
	})
}

// TestAWSParam_StageValueInput proves stage add/edit never launch $EDITOR on a
// non-TTY stdin, read --value-stdin, and apply the stdin value end to end
// (#985).
func TestAWSParam_StageValueInput(t *testing.T) {
	setupAWSEnv(t)
	setupTempHome(t)

	paramName := "/suve-e2e-test/stage-value-stdin/param"

	_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	t.Cleanup(func() {
		_, _, _ = runCommand(t, cmdparam.DeleteCommand(), "--yes", paramName)
	})

	t.Run("add without value on a non-TTY stdin fails", func(t *testing.T) {
		_, _, err := runSubCommandWithStdin(t, aws.StageParamCommand(), strings.NewReader(""), "add", paramName)
		require.ErrorContains(t, err, "value is required")
	})

	t.Run("add via --value-stdin", func(t *testing.T) {
		stdout, stderr, err := runSubCommandWithStdin(
			t, aws.StageParamCommand(), strings.NewReader("stdin-staged-value\n"), "add", paramName, "--value-stdin",
		)
		require.NoError(t, err, "add failed: stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, "Staged for creation")

		_, _, err = runSubCommand(t, aws.StageParamCommand(), "apply", "--yes")
		require.NoError(t, err)

		stdout, _, err = runCommand(t, cmdparam.ShowCommand(), "--raw", paramName)
		require.NoError(t, err)
		assert.Equal(t, "stdin-staged-value", strings.TrimSpace(stdout))
	})

	t.Run("edit without value on a non-TTY stdin fails", func(t *testing.T) {
		_, _, err := runSubCommandWithStdin(t, aws.StageParamCommand(), strings.NewReader(""), "edit", paramName)
		require.ErrorContains(t, err, "value is required")
	})

	t.Run("edit via --value-stdin", func(t *testing.T) {
		stdout, stderr, err := runSubCommandWithStdin(
			t, aws.StageParamCommand(), strings.NewReader("stdin-edited-value\n"), "edit", paramName, "--value-stdin",
		)
		require.NoError(t, err, "edit failed: stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, "Staged")

		stdout, _, err = runSubCommand(t, aws.StageParamCommand(), "diff")
		require.NoError(t, err)
		assert.Contains(t, stdout, "+stdin-edited-value")
	})
}
