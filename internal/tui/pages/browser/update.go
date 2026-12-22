//declscope:namespace browser
//
// Update dispatches the whole page from here: 39 of the Model's methods.
// One Bubble Tea Model is one unit however many files hold it, so these
// files share browser.go's namespace rather than each claiming their own.

package browser

import (
	"errors"
	"slices"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"

	"github.com/mpyw/suve/internal/provider/azure/appconfig/namespaces"
	"github.com/mpyw/suve/internal/tui/data"
	"github.com/mpyw/suve/internal/tui/nav"
	"github.com/mpyw/suve/internal/tui/termquirk"
)

// Update handles forwarded messages. It returns itself as the page (the app
// stores it back on the stack).
func (m *Model) Update(msg tea.Msg) (*Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		// The list value preview follows the (resizable) list inner width, so a
		// resize must recompute the previews (#783/#784).
		m.rebuildRows()

		return m, nil
	case listLoadedMsg:
		return m, m.onListLoaded(msg)
	case detailLoadedMsg:
		m.onDetailLoaded(msg)

		return m, nil
	case historyLoadedMsg:
		m.onHistoryLoaded(msg)

		return m, nil
	case stagedLoadedMsg:
		return m, m.onStagedLoaded(msg)
	case nav.Reload:
		return m, m.reload()
	case namespacesLoadedMsg:
		m.onNamespacesLoaded(msg)

		return m, nil
	case debounceMsg:
		if msg.seq != m.debounceSeq {
			return m, nil // superseded by a later edit
		}

		return m, m.loadListCmd()
	case spinner.TickMsg:
		var cmd tea.Cmd

		m.spinner, cmd = m.spinner.Update(msg)

		return m, cmd
	case tea.KeyPressMsg:
		return m.handleKey(msg)
	case tea.MouseClickMsg:
		return m.handleMouseClick(msg)
	case tea.MouseWheelMsg:
		return m.handleMouseWheel(msg)
	case tea.MouseMotionMsg:
		return m.handleMouseMotion(msg)
	case tea.MouseReleaseMsg:
		m.draggingDivider = false

		return m, nil
	default:
		return m, nil
	}
}

// onListLoaded applies a list response when it is not stale, rebuilds the rows,
// and (re)loads the selection's detail/history.
func (m *Model) onListLoaded(msg listLoadedMsg) tea.Cmd {
	if msg.token != m.token || msg.seq != m.listSeq {
		// Stale response: a newer list load supersedes it (seq), or it belongs to a
		// prior page whose seq collides with this one after a tab switch (token, #746).
		return nil
	}

	m.loading = false

	if msg.err != nil {
		m.listErr = msg.err.Error()

		return nil
	}

	m.listErr = ""

	// Preserve the selection by IDENTITY, not index. A replace can insert or
	// remove rows above the selection, so capture the selected entry's key first
	// and re-resolve it to its new index after the rows rebuild — otherwise the
	// clamped index silently slides the detail onto a neighbor after a mutation
	// reload (the GUI tracks selection by name; #699).
	prevKey, hadSelection := m.selectedKey()

	m.items = msg.res.Items
	m.rebuildRows()

	if hadSelection {
		m.reselect(prevKey)
	}

	return m.selectionCmd()
}

// onDetailLoaded applies a detail response and loads it into the value pane. A
// successful load clears the detail error so a prior transient failure never
// lingers over the freshly-loaded value.
func (m *Model) onDetailLoaded(msg detailLoadedMsg) {
	if msg.token != m.token || msg.seq != m.detailSeq {
		return // stale seq, or a prior page's response after a tab switch (#746)
	}

	if msg.err != nil {
		m.detailErr = msg.err.Error()
		m.detailOK = false

		return
	}

	m.detailErr = ""
	m.detail = msg.d
	m.detailOK = true
	m.valuePane.SetValue(msg.d.Value, msg.d.Secret)
}

// onHistoryLoaded applies a history response. A history error is surfaced on its
// own error line (never clearing the already-loaded value); a successful load
// clears it so a prior transient failure never lingers over good history.
func (m *Model) onHistoryLoaded(msg historyLoadedMsg) {
	if msg.token != m.token || msg.seq != m.historySeq {
		return // stale seq, or a prior page's response after a tab switch (#746)
	}

	if msg.err != nil {
		m.historyErr = msg.err.Error()

		return
	}

	m.historyErr = ""
	m.history.SetRows(historyEntries(m.styles, msg.rows, m.svcCap.TagsPerVersion))
	m.historyVersions = versionIDs(msg.rows)
}

// onStagedLoaded records the staged snapshot, rebuilds the rows so badges appear,
// and reports the staged count to the app for the Staging tab badge. Any probe
// read error is surfaced on the error line rather than swallowed: a
// store-construction hard-fail (a staging key-loss while encrypted state exists)
// shows its actionable message, and an ordinary transient read error shows a
// short "staged status unavailable" note — never full silence, which would hide
// every [staged] badge and make a staged entry look un-staged (#695). The tab
// badge counts entries + tag changes — the same definition the staging page uses
// — so the two surfaces share one count rather than oscillating between a
// deduplicated-key count and entries+tags (#693).
func (m *Model) onStagedLoaded(msg stagedLoadedMsg) tea.Cmd {
	if msg.token != m.token || msg.seq != m.stagedSeq {
		return nil // stale seq, or a prior page's response after a tab switch (#746)
	}

	if msg.err != nil {
		if storeErr, ok := errors.AsType[*data.StoreUnavailableError](msg.err); ok {
			m.stagedErr = storeErr.Error()
		} else {
			m.stagedErr = "staged status unavailable"
		}

		return nil
	}

	m.stagedErr = ""
	m.stagedKeys = msg.snap.Keys
	m.deleteStagedKeys = msg.snap.DeleteKeys
	m.entryStagedKeys = msg.snap.EntryKeys
	m.tagStagedKeys = msg.snap.TagKeys
	m.rebuildRows()

	service := m.svcCap.Service
	count := msg.snap.EntryCount + msg.snap.TagCount

	return func() tea.Msg { return nav.StagedCount{Service: service, Count: count} }
}

// CapturesInput reports whether a header text input (prefix or filter) is
// focused. While it is, the app forwards raw keystrokes here instead of applying
// its global key map, so a `q`/`1`/`y` typed into the filter is text, not a quit
// or tab jump.
func (m *Model) CapturesInput() bool {
	return m.focus == focusPrefix || m.focus == focusFilter
}

// CopyText returns the detail value pane's raw value for the clipboard WITHOUT
// changing its mask state: a `y` copy is a clipboard write, not a reveal, so the
// on-screen mask stays put and a copied secret never becomes a standing on-screen
// disclosure (#689). A transient status note reports the copy (and that a masked
// value stayed masked). The app calls this for the global `y` copy; false means
// there is nothing to copy.
func (m *Model) CopyText() (string, bool) {
	if !m.detailOK {
		return "", false
	}

	v := m.valuePane.RawValue()
	if v == "" {
		return "", false
	}

	if m.valuePane.Masked() {
		m.actionStatus = "copied (value stays masked)"
	} else {
		m.actionStatus = "copied"
	}

	return v, true
}

// errLines returns the active error lines in a stable order — list, detail,
// history, the staging-store/probe note, then the transient invalid-action
// status — each owned by its own source so a transient failure clears when that
// source next succeeds without masking or lingering over another source's state.
func (m *Model) errLines() []string {
	lines := make([]string, 0, 5) //nolint:mnd // the four error sources plus the action status

	for _, e := range []string{m.listErr, m.detailErr, m.historyErr, m.stagedErr, m.actionStatus} {
		if e != "" {
			lines = append(lines, e)
		}
	}

	return lines
}

// reload re-fetches the list and staged flags after a mutation (the app forwards
// nav.Reload). The list load re-issues the selection's detail/history on landing,
// so the value and badges reflect the write.
func (m *Model) reload() tea.Cmd {
	cmds := []tea.Cmd{m.loadListCmd()}
	if m.staging != nil {
		cmds = append(cmds, m.loadStagedCmd())
	}

	return tea.Batch(cmds...)
}

// onNamespacesLoaded merges discovered namespaces into the header filter,
// preserving the null option first and the all-namespaces option last.
func (m *Model) onNamespacesLoaded(msg namespacesLoadedMsg) {
	if msg.token != m.token || msg.seq != m.nsSeq || msg.err != nil {
		return // stale seq, or a prior page's response after a tab switch (#746)
	}

	// Preserve the currently-selected namespace VALUE across the rebuild, so an
	// inserted discovered namespace never silently changes what the current index
	// points at.
	current := m.currentNamespace()
	m.namespaces = namespaceOptions(msg.names)
	m.selectNamespace(current)
}

// selectLaunchNamespace starts the namespace filter on the launch namespace
// (#992). The launch value uses the CLI's `--namespace` grammar: "*" selects
// every namespace, and a literal (escapes decoded) selects that namespace, added
// as an option even before any setting in it is discovered. The filter holds one
// namespace or all of them, so an OR-list or a prefix wildcard, which it cannot
// express, starts on all namespaces, a superset of what was asked for.
func (m *Model) selectLaunchNamespace(raw string) {
	if raw == "" {
		return
	}

	literal, err := namespaces.Literal(raw)
	if err != nil {
		literal = namespaces.AllFilter
	}

	m.selectNamespace(literal)
}

// selectNamespace points the namespace filter at ns, inserting it before the
// all-namespaces option when it is not one yet, so a selected namespace that has
// no discovered settings (the launch namespace, or one emptied since) survives a
// namespace reload instead of silently falling back to the null namespace.
func (m *Model) selectNamespace(ns string) {
	if i := slices.Index(m.namespaces, ns); i >= 0 {
		m.nsIndex = i

		return
	}

	all := len(m.namespaces) - 1
	m.namespaces = slices.Insert(m.namespaces, all, ns)
	m.nsIndex = all
}

// handleKey routes a key: to a focused text input when editing, else to the
// page-local bindings, else to the focused list/history widget.
func (m *Model) handleKey(msg tea.KeyPressMsg) (*Model, tea.Cmd) {
	// Clear the transient invalid-action status on any key; a dead-end action
	// below re-sets it when the pressed key is itself invalid for the selection
	// (mirrors the staging page's #684 status handling).
	m.actionStatus = ""

	if m.focus == focusPrefix || m.focus == focusFilter {
		return m.handleInputKey(msg)
	}

	if handled, cmd := m.handleActionKey(msg); handled {
		return m, cmd
	}

	return m.handleNavKey(msg)
}

// handleInputKey drives the focused text input; Enter/Esc commit it and reload.
func (m *Model) handleInputKey(msg tea.KeyPressMsg) (*Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Select), key.Matches(msg, m.keys.Back):
		m.blurInputs()

		return m, m.loadListCmd()
	}

	var cmd tea.Cmd
	if m.focus == focusPrefix {
		m.prefix, cmd = m.prefix.Update(msg)
	} else {
		m.filter, cmd = m.filter.Update(msg)
	}

	// Debounce the reload so a burst of keystrokes issues one list load.
	return m, tea.Batch(cmd, m.debounce())
}

// handleActionKey handles the page-local action bindings. It returns handled=true
// when it claimed the key.
func (m *Model) handleActionKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	switch {
	case key.Matches(msg, prefixKey):
		m.focusPrefix()

		return true, nil
	case key.Matches(msg, filterKey):
		m.focusFilter()

		return true, nil
	case key.Matches(msg, valuesKey):
		return true, m.toggleValues()
	case key.Matches(msg, recursiveKey):
		return true, m.toggleRecursive()
	case key.Matches(msg, revealKey):
		// One reveal governs both the current value and the history values (GUI
		// parity: a single Show toggle). Flip the value pane, then mirror its mask
		// state onto the history so both surfaces reveal/hide together.
		m.valuePane.ToggleMask()
		m.history.SetReveal(!m.valuePane.Masked())

		return true, nil
	case key.Matches(msg, widenKey):
		m.stepListWidth(listWidthStep)

		return true, nil
	case key.Matches(msg, narrowKey):
		m.stepListWidth(-listWidthStep)

		return true, nil
	case key.Matches(msg, compareKey):
		m.toggleCompare()

		return true, nil
	case key.Matches(msg, spaceKey):
		return true, m.handleSpace()
	case key.Matches(msg, newKey):
		return true, m.openNew()
	case key.Matches(msg, editKey):
		if m.selectedIsDeleteStaged() {
			m.actionStatus = "cannot edit: staged for deletion — reset first"

			return true, nil
		}

		return true, m.openEdit()
	case key.Matches(msg, deleteKey):
		if m.selectedIsDeleteStaged() {
			m.actionStatus = "already staged for deletion — reset first"

			return true, nil
		}

		return true, m.openDelete()
	case key.Matches(msg, tagKey):
		// A no-tags service ignores `t` entirely (openTag is a no-op there), so it
		// must not surface a delete-staged status that implies tagging is otherwise
		// possible.
		if m.svcCap.HasTags && m.selectedIsDeleteStaged() {
			m.actionStatus = "cannot tag: staged for deletion — reset first"

			return true, nil
		}

		return true, m.openTag()
	case key.Matches(msg, restoreKey):
		return true, m.openRestore()
	}

	return false, nil
}

// focusPrefix / focusFilter move focus into the header prefix/filter input (the
// `p` / `/` keys, and a click on that field). CapturesInput then routes raw
// keystrokes to the input until it is committed.
func (m *Model) focusPrefix() {
	m.focus = focusPrefix
	m.prefix.Focus()
}

func (m *Model) focusFilter() {
	m.focus = focusFilter
	m.filter.Focus()
}

// toggleValues flips values-mode and reloads the list (the `v` key and a click on
// the values chip).
func (m *Model) toggleValues() tea.Cmd {
	m.valuesOn = !m.valuesOn

	return m.loadListCmd()
}

// toggleRecursive flips recursive listing (HasRecursiveList only; elsewhere
// `r`/⟳ is a plain refresh) and reloads the list (the `r` key and a click on the recursive chip).
func (m *Model) toggleRecursive() tea.Cmd {
	// A hierarchical service lists recursively on demand; elsewhere `r` is a
	// plain refresh.
	if m.svcCap.HasRecursiveList {
		m.recursive = !m.recursive
	}

	return m.loadListCmd()
}

// refreshList reloads the list (a click on the ⟳ refresh affordance).
func (m *Model) refreshList() tea.Cmd {
	return m.loadListCmd()
}

// stepListWidth widens (positive delta) or narrows (negative) the list pane by
// delta columns within the clamps — the keyboard counterpart to dragging the
// divider ([ / ]). It seeds from the current effective width so the first press
// steps off the default ratio rather than jumping. Rebuilding the rows keeps the
// value preview width in step with the new list width (#784).
func (m *Model) stepListWidth(delta int) {
	m.listWidth = clampListWidth(m.listOuterWidth(m.width)+delta, m.width)
	m.rebuildRows()
}

// setListWidth sets the list pane's outer width to place the divider under the
// given page-local column x (clamped), used while dragging the divider.
func (m *Model) setListWidth(x int) {
	m.listWidth = clampListWidth(x, m.width)
	m.rebuildRows()
}

// selectedIsDeleteStaged reports whether the currently-selected entry is staged
// for deletion. Editing, deleting, or tagging such an entry is a dead-end the
// reducer rejects post-submit, so the affordance is gated with a friendly status
// instead (#692), matching the GUI's staging tab, which hides those controls.
func (m *Model) selectedIsDeleteStaged() bool {
	item, ok := m.selectedItem()
	if !ok {
		return false
	}

	_, deleteStaged := m.deleteStagedKeys[dataStagedKey(item)]

	return deleteStaged
}

// openNew requests the create dialog. Creating while viewing all/multiple App
// Configuration namespaces is blocked (a write targets one concrete namespace —
// GUI parity); the browser surfaces the block as an error dialog.
func (m *Model) openNew() tea.Cmd {
	if m.svcCap.HasNamespaces && m.currentNamespace() == namespaces.AllFilter {
		return func() tea.Msg {
			return nav.OpenError{
				Title:   "Cannot create here",
				Message: "Select a single namespace (not *) before creating a setting.",
			}
		}
	}

	return func() tea.Msg {
		return nav.OpenEntryForm{
			Service:          m.svcCap.Service,
			Namespace:        m.currentNamespace(),
			DeleteStagedKeys: m.deleteStagedKeys,
		}
	}
}

// openEdit requests the edit dialog, seeded from the loaded detail (value/type/
// description). It is a no-op until a detail is loaded.
func (m *Model) openEdit() tea.Cmd {
	if !m.detailOK {
		return nil
	}

	req := nav.OpenEntryForm{
		Service:        m.svcCap.Service,
		Edit:           true,
		Name:           m.detail.Name,
		Namespace:      m.detail.Namespace,
		Value:          m.detail.Value,
		TypeLabel:      m.detail.TypeLabel,
		Description:    m.detail.Description,
		BaseModifiedAt: m.detail.Modified,
	}

	return func() tea.Msg { return req }
}

// openDelete requests the delete-confirm dialog for the selected entry.
func (m *Model) openDelete() tea.Cmd {
	item, ok := m.selectedItem()
	if !ok {
		return nil
	}

	return func() tea.Msg {
		return nav.OpenDelete{Service: m.svcCap.Service, Name: item.Name, Namespace: item.Namespace}
	}
}

// openTag requests the tag add/remove dialog for the selected entry (only when
// the service supports tags). It is seeded from the loaded detail — like openEdit
// — so the Remove action can offer the entry's CURRENT tags (m.detail.Tags)
// rather than a blind free-text key (#705); it is therefore a no-op until a
// detail is loaded, and the seeded tags always match the seeded name.
func (m *Model) openTag() tea.Cmd {
	if !m.svcCap.HasTags || !m.detailOK {
		return nil
	}

	req := nav.OpenTag{
		Service:   m.svcCap.Service,
		Name:      m.detail.Name,
		Namespace: m.detail.Namespace,
		Tags:      m.detail.Tags,
	}

	return func() tea.Msg { return req }
}

// openRestore requests the restore dialog (name input), only when the service
// supports restoring soft-deleted entries. The selected entry seeds the name.
func (m *Model) openRestore() tea.Cmd {
	if !m.svcCap.HasRestore {
		return nil
	}

	var name string
	if item, ok := m.selectedItem(); ok {
		name = item.Name
	}

	return func() tea.Msg {
		return nav.OpenRestore{Service: m.svcCap.Service, Name: name}
	}
}

// handleNavKey drives the focused list/history widget and the enter/esc
// focus transitions.
func (m *Model) handleNavKey(msg tea.KeyPressMsg) (*Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Up):
		return m, m.move(-1)
	case key.Matches(msg, m.keys.Down):
		return m, m.move(1)
	case key.Matches(msg, m.keys.Select):
		return m, m.onSelect()
	case key.Matches(msg, m.keys.Back):
		m.onBack()

		return m, nil
	}

	return m, nil
}

// move shifts the focused widget's selection; moving the list reloads the
// selection's detail/history. When the move scrolls the viewport on a terminal
// that mishandles Bubble Tea's scroll-region optimization (CloudShell), a full
// repaint is forced so the scroll renders cleanly (see internal/tui/termquirk).
func (m *Model) move(delta int) tea.Cmd {
	if m.focus == focusHistory {
		return termquirk.RepaintOnScroll(m.history.Move(delta), nil)
	}

	scrolled := m.list.Move(delta)

	return termquirk.RepaintOnScroll(scrolled, m.selectionCmd())
}

// onSelect: from the list it moves focus into the history; from the history in
// compare mode with two picks it opens the diff page.
func (m *Model) onSelect() tea.Cmd {
	if m.focus == focusList {
		if m.svcCap.HasVersionHistory && m.history.Len() > 0 {
			m.focus = focusHistory
		}

		return nil
	}

	return m.openDiff()
}

// onBack: from the history it returns focus to the list (clearing compare);
// from the list it is a no-op (the app owns page-stack pops).
func (m *Model) onBack() {
	if m.focus == focusHistory {
		m.history.SetCompare(false)
		m.focus = focusList
	}
}

// toggleCompare flips compare mode and moves focus into the history.
func (m *Model) toggleCompare() {
	if !m.svcCap.HasVersionHistory || m.history.Len() == 0 {
		return
	}

	m.focus = focusHistory
	m.history.SetCompare(!m.history.Compare())
}

// handleSpace picks a compare row in the history, or cycles the App Config
// namespace filter (the two are mutually exclusive: App Config has no history).
func (m *Model) handleSpace() tea.Cmd {
	if m.svcCap.HasNamespaces {
		return m.cycleNamespace()
	}

	if m.focus == focusHistory && m.history.Compare() {
		m.history.TogglePick()
	}

	return nil
}

// openDiff opens the diff page for the two picked history versions, ordered
// chronologically (older → newer) regardless of pick order. History rows are in
// display order (newest first, index 0), so the HIGHER index is the older
// version and becomes OldVersion; the lower index is the newer NewVersion. This
// keeps the diff reading old → new even when the user picks newest first.
func (m *Model) openDiff() tea.Cmd {
	i, j, ok := m.history.PickedVersions()
	if !ok {
		return nil
	}

	rows := m.currentHistoryVersions()
	if i >= len(rows) || j >= len(rows) {
		return nil
	}

	oldIdx, newIdx := max(i, j), min(i, j)

	req := nav.OpenDiff{
		Source:     m.source,
		Name:       m.detail.Name,
		Namespace:  m.currentNamespace(),
		OldVersion: rows[oldIdx],
		NewVersion: rows[newIdx],
	}

	return func() tea.Msg { return req }
}

// debounce schedules a settled reload for the current edit sequence.
func (m *Model) debounce() tea.Cmd {
	m.debounceSeq++
	seq := m.debounceSeq

	return tea.Tick(debounceDelay, func(time.Time) tea.Msg {
		return debounceMsg{seq: seq}
	})
}

// blurInputs leaves any focused text input and returns focus to the list. It
// advances debounceSeq so a still-pending debounce tick from the last keystroke
// is invalidated — the immediate commit reload supersedes it (no duplicate load).
func (m *Model) blurInputs() {
	m.prefix.Blur()
	m.filter.Blur()
	m.focus = focusList
	m.debounceSeq++
}

// cycleNamespace advances the App Config namespace filter and reloads the list.
func (m *Model) cycleNamespace() tea.Cmd {
	if len(m.namespaces) == 0 {
		return nil
	}

	m.nsIndex = (m.nsIndex + 1) % len(m.namespaces)

	return m.loadListCmd()
}

// currentNamespace returns the active App Config namespace filter value ("" for
// the null namespace or non-App-Config providers).
func (m *Model) currentNamespace() string {
	if !m.svcCap.HasNamespaces || m.nsIndex >= len(m.namespaces) {
		return ""
	}

	return m.namespaces[m.nsIndex]
}

// currentHistoryVersions returns the raw version identifiers in current display
// order, so a picked row index maps to its version.
func (m *Model) currentHistoryVersions() []string { return m.historyVersions }

// dataStagedKey builds the staged-key lookup for an item.
func dataStagedKey(it data.Item) data.StagedKey {
	return data.StagedKey{Name: it.Name, Namespace: it.Namespace}
}
