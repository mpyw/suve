package staging_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/timeutil"
)

func TestEntryPrinter_PrintEntry(t *testing.T) {
	t.Parallel()

	fixedTime := time.Date(2024, 1, 15, 10, 30, 0, 0, time.UTC)
	// The Staged timestamp is rendered through timeutil so it honors $TZ; assert
	// against the same TZ-aware representation rather than a hard-coded UTC one.
	stagedAt := timeutil.FormatDateTime(fixedTime)

	tests := []struct {
		name              string
		entryName         string
		entry             staging.Entry
		verbose           bool
		showDeleteOptions bool
		wantContains      []string
		wantNotContains   []string
	}{
		{
			name:      "update operation non-verbose",
			entryName: "/app/config",
			entry: staging.Entry{
				Operation: staging.OperationUpdate,
				Value:     new("test-value"),
				StagedAt:  fixedTime,
			},
			verbose:      false,
			wantContains: []string{"M", "/app/config"},
		},
		{
			name:      "delete operation non-verbose",
			entryName: "/app/secret",
			entry: staging.Entry{
				Operation: staging.OperationDelete,
				StagedAt:  fixedTime,
			},
			verbose:      false,
			wantContains: []string{"D", "/app/secret"},
		},
		{
			name:      "update operation verbose",
			entryName: "/app/config",
			entry: staging.Entry{
				Operation: staging.OperationUpdate,
				Value:     new("test-value"),
				StagedAt:  fixedTime,
			},
			verbose:      true,
			wantContains: []string{"M", "/app/config", "Staged:", stagedAt, "Value: test-value"},
		},
		{
			name:      "update operation verbose with long value",
			entryName: "/app/config",
			entry: staging.Entry{
				Operation: staging.OperationUpdate,
				Value:     new(strings.Repeat("x", 150)),
				StagedAt:  fixedTime,
			},
			verbose:      true,
			wantContains: []string{"M", "/app/config", "Staged:", "Value:", "..."},
		},
		{
			name:      "a long value is cut between characters (#1167)",
			entryName: "/app/config",
			entry: staging.Entry{
				Operation: staging.OperationUpdate,
				Value:     new("x" + strings.Repeat("あ", 150)),
				StagedAt:  fixedTime,
			},
			verbose:      true,
			wantContains: []string{"x" + strings.Repeat("あ", 99) + "..."},
		},
		{
			name:      "delete operation verbose without options",
			entryName: "/app/secret",
			entry: staging.Entry{
				Operation: staging.OperationDelete,
				StagedAt:  fixedTime,
			},
			verbose:           true,
			showDeleteOptions: true,
			wantContains:      []string{"D", "/app/secret", "Staged:"},
			wantNotContains:   []string{"Delete:"},
		},
		{
			name:      "delete operation verbose with force option",
			entryName: "/app/secret",
			entry: staging.Entry{
				Operation:     staging.OperationDelete,
				StagedAt:      fixedTime,
				DeleteOptions: &staging.DeleteOptions{Force: true},
			},
			verbose:           true,
			showDeleteOptions: true,
			wantContains:      []string{"D", "/app/secret", "Staged:", "Delete:", "force", "immediate", "no recovery"},
		},
		{
			name:      "delete operation verbose with recovery window",
			entryName: "/app/secret",
			entry: staging.Entry{
				Operation:     staging.OperationDelete,
				StagedAt:      fixedTime,
				DeleteOptions: &staging.DeleteOptions{RecoveryWindow: 7},
			},
			verbose:           true,
			showDeleteOptions: true,
			wantContains:      []string{"D", "/app/secret", "Staged:", "Delete:", "7 days recovery window"},
		},
		{
			name:      "delete operation verbose with showDeleteOptions false",
			entryName: "/app/secret",
			entry: staging.Entry{
				Operation:     staging.OperationDelete,
				StagedAt:      fixedTime,
				DeleteOptions: &staging.DeleteOptions{Force: true},
			},
			verbose:           true,
			showDeleteOptions: false,
			wantContains:      []string{"D", "/app/secret", "Staged:"},
			wantNotContains:   []string{"Delete:"},
		},
		{
			name:      "create operation non-verbose",
			entryName: "/app/new-config",
			entry: staging.Entry{
				Operation: staging.OperationCreate,
				Value:     new("new-value"),
				StagedAt:  fixedTime,
			},
			verbose:      false,
			wantContains: []string{"A", "/app/new-config"},
		},
		{
			name:      "create operation verbose",
			entryName: "/app/new-config",
			entry: staging.Entry{
				Operation: staging.OperationCreate,
				Value:     new("new-value"),
				StagedAt:  fixedTime,
			},
			verbose:      true,
			wantContains: []string{"A", "/app/new-config", "Staged:", "Value: new-value"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer

			printer := &staging.EntryPrinter{Writer: &buf}

			printer.PrintEntry(staging.EntryKey{Name: tt.entryName}, tt.entry, tt.verbose, tt.showDeleteOptions)

			output := buf.String()

			for _, want := range tt.wantContains {
				assert.Contains(t, output, want)
			}

			for _, notWant := range tt.wantNotContains {
				assert.NotContains(t, output, notWant)
			}
		})
	}
}
