package dialogs

import (
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/mpyw/suve/internal/tui/styles"
)

// confirmExecuteKey commits the Stage/Apply choice in the mode-confirm popup.
// Execution is Enter only: the popup is the final, deliberate step, so it does
// not also bind ctrl+s (which is the key that opened the popup from the form).
//
//nolint:gochecknoglobals // immutable dialog-local binding
var confirmExecuteKey = key.NewBinding(key.WithKeys("enter"))

// confirmToggleKey toggles the keep-tags checkbox while the popup shows it.
//
//nolint:gochecknoglobals // immutable dialog-local binding
var confirmToggleKey = key.NewBinding(key.WithKeys("space"))

// confirmResult is what a key press did to the mode-confirm popup.
type confirmResult int

// The delete/entry/tag dialogs switch on these results, so they are shared.
//
//declscope:shared
const (
	// confirmNone: the key changed the selection or was ignored — stay open.
	confirmNone confirmResult = iota
	// confirmExecute: enter — run the mutation with the chosen mode.
	confirmExecute
	// confirmBack: esc — dismiss the popup and return to the form/controls.
	confirmBack
)

// modeConfirm is the shared Stage/Apply confirmation popup shown before a write
// commits. It replaces the old inline Mode toggle so the Stage-vs-Apply choice is
// always an explicit, visible step — never silently defaulted by a submit from a
// field that never reached the toggle. The owning dialog holds one, routes keys to
// Update while it is open, and renders View in place of its form/controls (the app
// shell frames and centers it, so it reads as a compact popup).
//
//declscope:shared
type modeConfirm struct {
	staged bool
	// asksTags offers the keep-tags checkbox for an immediate write. A staged write
	// has no such choice, because the apply decides.
	asksTags bool
	dropTags bool
	//declscope:private
	title string
}

// newModeConfirm builds the popup seeded with the dialog's title and current mode
// (staged by default when the service supports staging).
//
//declscope:shared
func newModeConfirm(title string, staged bool) modeConfirm {
	return modeConfirm{title: title, staged: staged}
}

// Update folds a key press into the popup: ←/↑ pick Stage, →/↓ pick Apply
// immediately, space toggles the keep-tags checkbox, enter commits, esc goes back.
// Any other key is ignored (the popup swallows it so it never leaks into the form
// underneath).
func (c *modeConfirm) Update(msg tea.KeyPressMsg) confirmResult {
	switch {
	case key.Matches(msg, escKey):
		return confirmBack
	case key.Matches(msg, confirmExecuteKey):
		return confirmExecute
	case key.Matches(msg, navLeft), key.Matches(msg, navUp), key.Matches(msg, navDec):
		c.staged = true
	case key.Matches(msg, navRight), key.Matches(msg, navDown), key.Matches(msg, navInc):
		c.staged = false
	case key.Matches(msg, confirmToggleKey) && c.showsTags():
		c.dropTags = !c.dropTags
	}

	return confirmNone
}

// showsTags reports whether the keep-tags checkbox is visible.
func (c *modeConfirm) showsTags() bool { return c.asksTags && !c.staged }

// View renders the popup body: the owning dialog's title, the Stage/Apply radio
// (the same modeLabel the dialogs have always drawn), the keep-tags checkbox when
// it applies, and the key hint.
func (c *modeConfirm) View(st styles.Styles) string {
	var b strings.Builder

	b.WriteString(st.PaneTitle.Render(c.title))
	b.WriteString("\n\n")
	b.WriteString(modeLabel(c.staged))

	hint := "←→: choose · enter: confirm · esc: back"

	if c.showsTags() {
		b.WriteString("\n\n" + checkbox(!c.dropTags) + " " + keepTagsLabel)

		hint = "←→: choose · space: toggle · enter: confirm · esc: back"
	}

	b.WriteString("\n\n")
	b.WriteString(st.PageHint.Render(hint))

	return b.String()
}
