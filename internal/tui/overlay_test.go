//declscope:namespace app
//
// Tests of the dialog overlay, drawn by the App.
//
// The top level of internal/tui holds one device — the app shell — and
// every separable unit lives in a subpackage, so these files share
// app.go's namespace rather than each claiming their own.

//nolint:testpackage // white-box: puts fake pages and dialogs on the App's stacks
package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mpyw/suve/internal/provider"
)

const (
	overlayWidth  = 80
	overlayHeight = 24
	// overlayCaret is the caret a focused text input draws.
	overlayCaret = "\x1b[7m \x1b[0m"
)

// overlayPage fills every row of the page with one line.
type overlayPage struct {
	recordingPage

	line string
}

func (p *overlayPage) View(_, height int) string {
	return strings.TrimSuffix(strings.Repeat(p.line+"\n", height), "\n")
}

// overlayDialog is a dialog with fixed content.
type overlayDialog struct {
	fakeDialog

	content string
}

func (d *overlayDialog) View() string { return d.content }

func overlayApp(t *testing.T, line string, contents ...string) *App {
	t.Helper()

	m := newApp(config{scope: provider.Scope{Provider: provider.ProviderAWS}, target: awsTargetFixture()})
	m = updateApp(t, m, tea.WindowSizeMsg{Width: overlayWidth, Height: overlayHeight})
	m.pages = []page{&overlayPage{line: line}}

	for _, content := range contents {
		m.dialogs = append(m.dialogs, &overlayDialog{content: content})
	}

	return m
}

// overlayRows returns the drawn rows without styling.
func overlayRows(m *App) []string {
	return strings.Split(ansi.Strip(m.View().Content), "\n")
}

// TestView_DialogCenteredOverPage pins that a dialog is drawn in the center, where
// a click on it is resolved, and that the page around it stays visible (#1181).
func TestView_DialogCenteredOverPage(t *testing.T) {
	t.Parallel()

	m := overlayApp(t, strings.Repeat("x", overlayWidth), "hello")
	rows := overlayRows(m)
	require.Len(t, rows, overlayHeight)

	// The box is 11 columns (5 of text, 2+2 of padding, 1+1 of border) by 3 rows.
	const left, top, right = 34, 10, 35

	for i, box := range []string{"╭─────────╮", "│  hello  │", "╰─────────╯"} {
		assert.Equal(t, strings.Repeat("x", left)+box+strings.Repeat("x", right), rows[top+i])
	}

	assert.Contains(t, rows[0], "suve", "the status bar stays visible")
	assert.Equal(t, strings.Repeat("x", overlayWidth), rows[top-1], "the page above the box stays visible")

	x, y, ok := m.dialogHits.Origin("0")
	require.True(t, ok)
	assert.Equal(t, [2]int{left, top}, [2]int{x, y}, "a click is resolved where the box is drawn")
}

// TestView_DialogStack pins that a later dialog is drawn over an earlier one.
func TestView_DialogStack(t *testing.T) {
	t.Parallel()

	rows := overlayRows(overlayApp(t, strings.Repeat("x", overlayWidth), "the first dialog", "top"))

	assert.Contains(t, rows[11], "│  the│  top  │alog  │")
}

// TestView_DialogOverWideCharacters pins that a double-width character cut by the
// edge of the box does not shift the box or the rest of the row.
func TestView_DialogOverWideCharacters(t *testing.T) {
	t.Parallel()

	// The leading "x" puts the box edges in the middle of a character on one of the
	// two pages, whatever the parity of the box position is.
	for _, line := range []string{
		strings.Repeat("あ", overlayWidth/2),
		"x" + strings.Repeat("あ", overlayWidth/2-1) + "x",
	} {
		for _, content := range []string{"hello", "hello!"} {
			m := overlayApp(t, line, content)
			rows := overlayRows(m)
			x, y, ok := m.dialogHits.Origin("0")
			require.True(t, ok)

			before, after, found := strings.Cut(rows[y+1], "│  "+content+"  │")
			require.True(t, found, rows[y+1])
			assert.Equal(t, x, lipgloss.Width(before), rows[y+1])
			assert.Equal(t, overlayWidth-x-len(content)-6, lipgloss.Width(after), rows[y+1])
		}
	}
}

// TestAppCursor_DialogOverPageCaret pins that only the top dialog places the
// terminal cursor while it is open, also when the page behind it shows a caret.
func TestAppCursor_DialogOverPageCaret(t *testing.T) {
	t.Parallel()

	line := "abc" + overlayCaret

	cursor := overlayApp(t, line).View().Cursor
	require.NotNil(t, cursor, "without a dialog, the page places the cursor")
	assert.Equal(t, 3, cursor.X)

	m := overlayApp(t, line, "a\nhello"+overlayCaret)
	cursor = m.View().Cursor
	require.NotNil(t, cursor)

	x, y, ok := m.dialogHits.Origin("0")
	require.True(t, ok)
	assert.Equal(t, tea.Position{X: x + 3 + len("hello"), Y: y + 2}, cursor.Position)

	assert.Nil(t, overlayApp(t, line, "hello").View().Cursor, "a dialog without a caret has no cursor")
	assert.Nil(t, overlayApp(t, line, overlayCaret, "hello").View().Cursor, "nor does the dialog below the top one")
}
