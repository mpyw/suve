package dialogs

import (
	"context"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	huh "charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/samber/lo"

	"github.com/mpyw/suve/internal/capability"
	"github.com/mpyw/suve/internal/tui/data"
	"github.com/mpyw/suve/internal/tui/styles"
)

// TagInput configures a tag dialog.
type TagInput struct {
	Ctx       context.Context //nolint:containedctx // Run context threaded into the mutation command; mirrors the browser
	Mutator   data.Mutator
	Service   string
	Styles    styles.Styles
	Name      string
	Namespace string
	// Tags is the entry's current tag set, offered as the Remove action's choices
	// (#705). Empty when the caller has none to offer, in which case the Remove
	// action is not offered (#761).
	Tags []data.Tag
	// StagedOnly opens the dialog from a staged-only surface (the staging review
	// page): the mode toggle is hidden and the tag write is forced staged.
	StagedOnly bool
}

// tagForm is the tag add/remove dialog: an action select (Add/Remove), a key
// input, a value input (used by Add), and a mode toggle. It embeds a huh form.
type tagForm struct {
	dialogLayout

	ctx     context.Context //nolint:containedctx // the mutation command needs the Run context; mirrors the browser
	mutator data.Mutator
	svcCap  capability.ServiceCapability
	service string
	styles  styles.Styles

	name      string
	namespace string
	// tags is the entry's current tag set, seeding the Remove action's choices so
	// an untag can only target a tag that is actually present (#705). Empty when the
	// caller has none to offer (e.g. the staging review page, or an entry with no
	// loaded tags), in which case the Remove action is not offered at all (#761)
	// rather than luring the user into a select with nothing to pick.
	tags []data.Tag

	remove   bool
	tagKey   string // Add: the free-text key to add
	tagValue string // Add: the value to add
	// removeKey is the key chosen for removal, bound to the Remove action's select
	// (seeded from tags). It is distinct from the Add key so a typed Add key never
	// masquerades as a removable one.
	removeKey string
	staged    bool
	// stagedOnly hides the mode toggle and forces a staged tag write (the staging
	// review page's tag path); the browser leaves it false and keeps the toggle.
	stagedOnly bool
	// builtRemove records the action the current form was built for, so Update can
	// rebuild the form when the action toggles — morphing the key field between the
	// free-text Add input and the Remove select of existing tags.
	builtRemove bool

	// initTagKey/initTagValue snapshot the seeded Add free-text fields so the
	// discard guard (#790) can tell a dirty form from a clean one. The Remove
	// select carries no typed data, so only the Add inputs are tracked.
	initTagKey   string
	initTagValue string
	// armed records that a first Esc on a dirty form has shown the discard notice;
	// a second consecutive Esc then discards. Any other key resets it.
	armed bool

	form *huh.Form

	// confirming/confirm drive the Stage/Apply popup shown before the tag write
	// commits (replacing the old inline Mode toggle).
	confirming bool
	confirm    modeConfirm

	busy   bool
	err    string
	notice string
}

// NewTagForm builds a tag add/remove dialog.
func NewTagForm(in TagInput) (Model, tea.Cmd) {
	svcCap := in.Mutator.Capability()

	d := &tagForm{
		ctx:        in.Ctx,
		mutator:    in.Mutator,
		svcCap:     svcCap,
		service:    in.Service,
		styles:     in.Styles,
		name:       in.Name,
		namespace:  in.Namespace,
		tags:       in.Tags,
		stagedOnly: in.StagedOnly,
		// Staged by default when the service supports staging; a staged-only surface
		// forces staged regardless (its toggle is hidden too).
		staged: svcCap.HasStaging || in.StagedOnly,
	}

	cmd := d.rebuildForm()

	return d, cmd
}

func (d *tagForm) Busy() bool { return d.busy }

func (d *tagForm) Update(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		d.setSize(msg)

		return d, d.syncFormSize()
	case mutationResultMsg:
		return d.onResult(msg)
	case tea.KeyPressMsg:
		if d.busy {
			return d, nil // double-submit guard
		}

		// The Stage/Apply popup owns every key while it is open.
		if d.confirming {
			return d.updateConfirm(msg)
		}

		if key.Matches(msg, escKey) {
			return d.handleEsc()
		}

		// Any other key resets the discard-armed state so a later single Esc
		// re-arms (a stray Esc after typing does not silently discard).
		d.disarm()
	}

	// The popup opens on a completed form. Any message that reaches that form, such as
	// a cursor blink, would open the popup again and reset its choices.
	if d.busy || d.confirming {
		return d, nil
	}

	form, cmd := d.form.Update(msg)
	if f, ok := form.(*huh.Form); ok {
		d.form = f
	}

	// The action toggled: rebuild so the key field morphs between the free-text Add
	// input and the Remove select of existing tags. Clear any stale error first.
	if d.remove != d.builtRemove {
		d.err = ""

		return d, d.rebuildForm()
	}

	switch d.form.State {
	case huh.StateCompleted:
		// Completing the huh form (Enter on the last field) opens the Stage/Apply
		// popup (the tag form is all single-line fields, so Enter drives it).
		return d.beginSubmit()
	case huh.StateAborted:
		return d, canceledCmd
	case huh.StateNormal:
	}

	return d, repaintFormScroll(d.form, msg, cmd)
}

// InterceptEsc opts the form into the shell's discard guard (#790): the shell
// forwards Esc into Update (see handleEsc) rather than bare-popping the dialog.
func (*tagForm) InterceptEsc() bool { return true }

func (d *tagForm) View() string {
	// The Stage/Apply popup replaces the whole form body while it is open.
	if d.confirming {
		return d.confirm.View(d.styles)
	}

	var b strings.Builder

	b.WriteString(d.header())
	b.WriteString("\n\n")

	if d.busy {
		b.WriteString(d.styles.PageHint.Render("working…"))

		return b.String()
	}

	b.WriteString(d.form.View())
	b.WriteString("\n")
	b.WriteString(d.footer())

	return b.String()
}

func (d *tagForm) rebuildForm() tea.Cmd {
	// Defensive: Remove is only ever offered when there are removable tags (below),
	// so d.remove cannot be true with an empty tag set — but if it somehow is (e.g.
	// a stale toggle), fall back to Add rather than rendering a dead-end. This keeps
	// removeField's select honest: it is only built over a non-empty tag set.
	if d.remove && len(d.tags) == 0 {
		d.remove = false
	}

	// Remove is offered only when the entry has a current tag set to constrain it
	// (#705 made Remove a select over existing tags, dropping the free-text
	// fallback). Two surfaces have no removable tags and so offer Add only:
	//   - a staged-only surface (the staging review page) knows only the staged
	//     deltas, never the remote tag set — removing a remote tag is done from the
	//     browser, where the tag set is visible;
	//   - an entry with no loaded tags has nothing to untag at all.
	// Offering Remove in either state is a dead-end: the user picks it and then
	// cannot select anything (#761). Gating it here mirrors how the mode toggle is
	// hidden on the staged-only surface.
	actionOpts := []huh.Option[bool]{huh.NewOption("Add tag", false)}
	if !d.stagedOnly && len(d.tags) > 0 {
		actionOpts = append(actionOpts, huh.NewOption("Remove tag", true))
	}

	var fields []huh.Field

	// Offer the Action select only when there is a genuine choice (Add vs Remove).
	// When Remove is not available — a staged-only surface, or an entry with no
	// removable tags — Add is the only action, and a one-option inline select that
	// still demands an Enter to move past is pure friction (it cannot be changed and
	// the user cannot tell it is inert). Drop it and open straight on the Key field
	// with remove forced false; the header already says this is the tag dialog.
	if len(actionOpts) > 1 {
		fields = append(fields, huh.NewSelect[bool]().Key("action").Title("Action").Inline(true).
			Options(actionOpts...).Value(&d.remove))
	} else {
		d.remove = false
	}

	// The key field morphs with the action: Add takes a free-text key + value (a
	// new tag is legitimately open-ended); Remove is constrained to the entry's
	// CURRENT tags so an untag can only target a tag that is actually present —
	// mirroring the GUI's per-chip remove — instead of a blind free-text key that
	// would invite a guaranteed stage-time/provider failure (#705).
	if d.remove {
		fields = append(fields, d.removeField())
	} else {
		fields = append(fields,
			huh.NewInput().Key("tagkey").Title("Key").Value(&d.tagKey).Validate(requiredField("key")),
			huh.NewInput().Key("tagvalue").Title("Value").Placeholder("(add only)").Value(&d.tagValue),
		)
	}

	d.builtRemove = d.remove

	// The Stage/Apply choice is the mode-confirm popup opened on submit (see
	// beginSubmit), not an inline field — so it is always an explicit step and is
	// skipped only when there is no genuine choice (no staging, or a staged-only
	// surface).

	d.form = huh.NewForm(huh.NewGroup(fields...)).
		WithWidth(dialogContentWidth).
		WithShowHelp(false).
		WithShowErrors(true)

	// Init the (re)built form, then cap its body to the known terminal size so a
	// retry after an error never renders at full natural height off-screen.
	return tea.Batch(d.form.Init(), d.syncFormSize())
}

// removeField builds the Remove action's key field: a select of the entry's
// current tags (labelled "key=value", valued by key so it routes straight to
// RemoveTag). The select binds removeKey, which huh seeds to the first tag on
// build, so a Remove always has a valid target. It is only reached with a
// non-empty tag set — Remove is not offered otherwise (#761) — so there is no
// empty-state branch to guard.
func (d *tagForm) removeField() huh.Field {
	opts := lo.Map(d.tags, func(t data.Tag, _ int) huh.Option[string] {
		return huh.NewOption(t.Key+"="+t.Value, t.Key)
	})

	return huh.NewSelect[string]().Key("removekey").Title("Tag").Options(opts...).Value(&d.removeKey)
}

// syncFormSize re-caps the embedded form's scrollable body to the current
// terminal size and footer (see the entry form for the full rationale): huh caps
// the group at min(naturalHeight, budget) so the form scrolls with the focused
// field kept in view rather than clipping the submit control off the bottom.
func (d *tagForm) syncFormSize() tea.Cmd {
	if d.form == nil || !d.sized() {
		return nil
	}

	form, cmd := d.form.Update(tea.WindowSizeMsg{Width: dialogContentWidth, Height: d.formBodyHeight()})
	if f, ok := form.(*huh.Form); ok {
		d.form = f
	}

	return cmd
}

// formBodyHeight is the height budget for the form body: the frame's inner
// height less the title, its blank spacer, and the footer (any active error plus
// the hint).
func (d *tagForm) formBodyHeight() int {
	around := lipgloss.Height(d.header()) + titleSpacerRows + lipgloss.Height(d.footer())

	return max(d.availHeight()-around, minFormBody)
}

// handleEsc implements the discard guard: on a DIRTY form (a typed Add key/value)
// the first Esc arms a confirmation (shows the notice, stays open); a second
// consecutive Esc — or any Esc on a clean form — discards.
func (d *tagForm) handleEsc() (Model, tea.Cmd) {
	if d.dirty() && !d.armed {
		d.armed = true
		d.notice = discardNotice

		return d, d.syncFormSize()
	}

	return d, canceledCmd
}

// dirty reports whether the Add free-text fields diverge from empty. Only the Add
// inputs carry typed data to lose; the Remove select is a pick from existing tags.
func (d *tagForm) dirty() bool {
	return d.tagKey != d.initTagKey || d.tagValue != d.initTagValue
}

// disarm clears the discard-armed state (and its notice) after any non-Esc key,
// so the two Escs must be consecutive.
func (d *tagForm) disarm() {
	if d.armed {
		d.armed = false
		d.notice = ""
	}
}

// beginSubmit is the submit path, reached when the huh form completes (Enter on the
// last field). It opens the Stage/Apply popup when the service offers a genuine
// choice, otherwise runs the tag write directly. huh has validated every field
// (including the required Add key) by the time the form completes.
func (d *tagForm) beginSubmit() (Model, tea.Cmd) {
	d.err = ""
	d.notice = ""

	if d.svcCap.HasStaging && !d.stagedOnly {
		d.confirm = newModeConfirm("Tag — "+clipName(d.name, d.namespace), d.staged)
		d.confirming = true

		return d, nil
	}

	d.busy = true

	return d, d.submit()
}

// updateConfirm folds a key press into the open Stage/Apply popup: enter commits
// with the chosen mode, esc returns to the form (rebuilding it when a huh
// StateCompleted got us here).
func (d *tagForm) updateConfirm(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	switch d.confirm.Update(msg) {
	case confirmExecute:
		d.staged = d.confirm.staged
		d.confirming = false
		d.busy = true

		return d, d.submit()
	case confirmBack:
		d.confirming = false
		if d.form.State == huh.StateCompleted {
			return d, d.rebuildForm()
		}

		return d, d.syncFormSize()
	case confirmNone:
	}

	return d, nil
}

func (d *tagForm) submit() tea.Cmd {
	key := data.StagedKey{Name: d.name, Namespace: d.namespace}
	remove := d.remove
	// Remove routes the key chosen from the existing-tags select; Add routes the
	// free-text key + value.
	removeKey := d.removeKey
	tagKey, tagValue := d.tagKey, d.tagValue
	staged := d.staged
	mut, ctx := d.mutator, d.ctx

	return runMutation(func() (data.WriteOutcome, error) {
		if remove {
			return mut.RemoveTag(ctx, key, removeKey, staged)
		}

		return mut.AddTag(ctx, key, tagKey, tagValue, staged)
	})
}

func (d *tagForm) onResult(msg mutationResultMsg) (Model, tea.Cmd) {
	d.busy = false

	if msg.err != nil {
		d.err = msg.err.Error()

		return d, d.rebuildForm()
	}

	return d, doneCmd(d.service, tagStatus(d.remove, d.staged, msg.outcome), d.staged)
}

// header renders the dialog title, wrapping the entry name to the dialog width so
// a long name does not overflow the box.
func (d *tagForm) header() string {
	return d.fit(d.styles.PaneTitle.Render("Tag — " + clipName(d.name, d.namespace)))
}

// footer renders the pinned rows below the form: any active error and discard
// notice (each wrapped to the dialog width and capped so the form keeps at least
// minFormBody rows) then the key hint.
func (d *tagForm) footer() string {
	parts := make([]string, 0, 3) //nolint:mnd // at most error + notice + hint

	// Wrap the hint to the dialog's fixed content width so the (longer, #791) key
	// hint folds to a second line at the minimum size instead of overflowing the
	// border, and the box keeps the form's width.
	hint := d.styles.PageHint.Width(dialogContentWidth).
		Render("tab/↑↓: fields · enter: next · esc: cancel")
	reserved := lipgloss.Height(d.header()) + titleSpacerRows + minFormBody + lipgloss.Height(hint)

	if d.err != "" {
		line := d.wrapCapped(d.styles.ErrorText.Render(d.err), d.errBudget(reserved))
		parts = append(parts, line)
		reserved += lipgloss.Height(line)
	}

	if d.notice != "" {
		parts = append(parts, d.wrapCapped(d.styles.Banner.Render(d.notice), d.errBudget(reserved)))
	}

	parts = append(parts, hint)

	return strings.Join(parts, "\n")
}

// tagStatus voices the tag outcome.
func tagStatus(remove, staged bool, o data.WriteOutcome) string {
	switch {
	case o.Skipped:
		return "No change — same as the current tags; nothing staged."
	case o.Unstaged:
		return "Reverted to the current tags — change auto-unstaged."
	}

	verb := "tag add"
	if remove {
		verb = "tag removal"
	}

	if staged {
		return "Staged " + verb + "."
	}

	return "Applied " + verb + "."
}
