<script lang="ts">
  import { onDestroy, onMount, untrack } from 'svelte';
  import type * as capabilityModel from '../../bindings/github.com/mpyw/suve/internal/capability/models';
  import { SecretAddTag, SecretCreate, SecretDelete, SecretDiff, SecretList, SecretLog, SecretRemoveTag, SecretRestore, SecretShow, SecretUpdate, StagingAdd, StagingAddTag, StagingCheckStatus, StagingDelete, StagingEdit, StagingRemoveTag } from '../../bindings/github.com/mpyw/suve/internal/gui/app';
  import type * as gui from '../../bindings/github.com/mpyw/suve/internal/gui/models';
  import DiffDisplay from './DiffDisplay.svelte';
  import CloseIcon from './icons/CloseIcon.svelte';
  import EyeIcon from './icons/EyeIcon.svelte';
  import EyeOffIcon from './icons/EyeOffIcon.svelte';
  import Modal from './Modal.svelte';
  import Notice from './Notice.svelte';
  import StagingBanner from './StagingBanner.svelte';
  import TagList from './TagList.svelte';
  import { createDiffMode } from './useDiffMode.svelte';
  import { capitalize, createDebouncer, formatDate, formatJsonValue, maskValue, parseError, stagingNotice } from './viewUtils';
  import './common.css';

  interface Props {
    // App mounts a view only for a service the provider offers.
    capability: capabilityModel.ServiceCapability;
    // The provider's display name, for the tags hint.
    providerName?: string;
    onnavigatetostaging?: () => void;
    onstagingchange?: () => void;
  }

  let { capability, providerName = '', onnavigatetostaging, onstagingchange }: Props = $props();

  // Capability-driven visibility: App mounts this view only with the service's
  // capability, so every flag is read as-is.
  const stagingEnabled = $derived(capability.hasStaging);
  // The word for one item ("secret") in titles and prompts.
  const itemNoun = $derived(capability.itemNoun);
  const ItemNoun = $derived(capitalize(capability.itemNoun));
  const tagsEnabled = $derived(capability.hasTags);
  // Azure Key Vault scopes tags per version: show them inside each Version
  // History entry (add/remove only on the latest) instead of one resource-level
  // list. Every other provider keeps the single top-level TagList.
  const tagsPerVersion = $derived(capability.tagsPerVersion);
  const historyEnabled = $derived(capability.hasVersionHistory);
  const restoreEnabled = $derived(capability.hasRestore);
  // The Description input is shown only where the provider persists it (AWS
  // Secrets Manager, Google Cloud Secret Manager); Azure Key Vault ignores it,
  // so it stays hidden.
  const descriptionEnabled = $derived(capability.hasDescription);
  const forceDeleteEnabled = $derived(capability.hasForceDelete);
  const recoveryWindowEnabled = $derived(capability.hasRecoveryWindow);

  // Version labels and per-version state are two independent concepts (#419), so
  // render each from the field that actually carries it rather than guessing
  // from the provider string. AWS Secrets Manager populates labels
  // (AWSCURRENT/AWSPENDING/...); Google Cloud + Azure Key Vault populate state
  // (enabled/disabled/destroyed). A version never has both.

  const debounce = createDebouncer(300);
  const diffMode = createDiffMode<string>();

  // Cancel a pending filter debounce on unmount so it can't fire against a new
  // provider after a {#key} remount.
  onDestroy(() => debounce.cancel());

  let prefix = $state('');
  let filter = $state('');
  let withValue = $state(false);

  // Track if initial load has happened
  let initialLoadDone = $state(false);

  interface LoadSecretsOptions {
    prefix: string;
    filter: string;
    withValue: boolean;
  }

  // Reload when the checkbox changes. prefix/filter are intentionally NOT
  // dependencies — the debounced oninput handlers own text-input reloads, so
  // typing doesn't fire a backend list on every keystroke.
  $effect(() => {
    const trackedWithValue = withValue;
    if (initialLoadDone) {
      loadSecrets(untrack(() => ({ prefix, filter, withValue: trackedWithValue })));
    }
  });

  function handlePrefixInput() {
    debounce(() => loadSecrets({ prefix, filter, withValue }));
  }

  function handleFilterInput() {
    debounce(() => loadSecrets({ prefix, filter, withValue }));
  }
  let loading = $state(false);
  let error = $state('');
  // Says that the last staging write staged nothing (#1169).
  let notice = $state('');

  // Monotonic request id. Filter/prefix input is debounced, but debounce only
  // delays dispatch — it does not serialize in-flight requests. A slow broader
  // query resolving after a fast narrower one would otherwise overwrite the list
  // with stale rows. Each loadSecrets bumps the id and only the latest run may
  // assign entries (#539).
  let loadSeq = 0;

  let entries: gui.SecretListEntry[] = $state([]);
  let selectedSecret: string | null = $state(null);
  let secretDetail: gui.SecretShowResult | null = $state(null);
  // Monotonic id of the latest selection (see selectSecret).
  let detailSeq = 0;
  let secretLog: gui.SecretLogEntry[] = $state([]);
  let detailLoading = $state(false);
  let showValue = $state(false);

  // Staging status for the selected item
  let stagingStatus: { hasEntry: boolean; hasTags: boolean } | null = $state(null);

  // Modal states
  let showCreateModal = $state(false);
  let showEditModal = $state(false);
  let showDeleteModal = $state(false);
  let showDiffModal = $state(false);
  let showRestoreModal = $state(false);
  let createForm = $state({ name: '', value: '', description: '' });
  let editForm = $state({ name: '', value: '', description: '', baseModifiedAt: '' });
  // The description the edit form was opened with.
  let shownDescription = '';
  let deleteTarget = $state('');
  let forceDelete = $state(false);
  let modalLoading = $state(false);
  let modalError = $state('');
  // Whether an immediate update copies the tags and the content type of the current
  // version (tagsPerVersion only). A staged one leaves that to the apply.
  let keepTags = $state(true);
  let immediateMode = $state(false); // When false (default), changes are staged
  // When staging is unavailable, every write is immediate (no staging toggle).
  const immediate = $derived(immediateMode || !stagingEnabled);

  // Diff state
  let diffResult: gui.SecretDiffResult | null = $state(null);

  // Restore state
  let restoreTarget = $state('');

  // Tag state
  let showTagModal = $state(false);
  let tagForm = $state({ key: '', value: '' });
  let tagLoading = $state(false);
  let tagError = $state('');

  // Tag remove state
  let showRemoveTagModal = $state(false);
  let removeTagTarget = $state('');
  let removeTagLoading = $state(false);
  let removeTagError = $state('');

  async function loadSecrets(opts: LoadSecretsOptions) {
    const seq = ++loadSeq;
    loading = true;
    error = '';
    try {
      const result = await SecretList(opts.prefix, opts.withValue, opts.filter);
      if (seq !== loadSeq) return; // superseded by a newer query
      entries = result?.entries || [];
    } catch (e) {
      if (seq !== loadSeq) return; // superseded by a newer query
      error = parseError(e);
      entries = [];
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  async function selectSecret(name: string) {
    // Only the latest selection may fill the detail pane: an earlier Show that
    // resolves late, or a failed Show, must never leave another item's value,
    // version or tags under the new title (#981).
    const seq = ++detailSeq;
    selectedSecret = name;
    secretDetail = null;
    secretLog = [];
    detailLoading = true;
    showValue = withValue;
    stagingStatus = null;
    error = '';
    // History is best-effort: fetch it only when supported, and use allSettled
    // so a failed SecretLog never blanks out the value shown by SecretShow.
    const [detailResult, logResult] = await Promise.allSettled([
      SecretShow(name),
      historyEnabled ? SecretLog(name, 10) : Promise.resolve(null),
    ]);
    if (seq !== detailSeq) return; // superseded by a newer selection
    if (detailResult.status === 'fulfilled') {
      secretDetail = detailResult.value;
    } else {
      error = parseError(detailResult.reason);
    }
    secretLog = logResult.status === 'fulfilled' ? (logResult.value?.entries ?? []) : [];
    detailLoading = false;

    // Decoupled staging status: only for staging-capable providers; a failure
    // just means no banner and never breaks the detail pane.
    if (stagingEnabled) {
      try {
        const status = await StagingCheckStatus('secret', name, '');
        if (seq === detailSeq) stagingStatus = status;
      } catch {
        if (seq === detailSeq) stagingStatus = null;
      }
    }
  }

  function closeDetail() {
    detailSeq++; // drop any selection still loading
    detailLoading = false;
    selectedSecret = null;
    secretDetail = null;
    secretLog = [];
    showValue = false;
    stagingStatus = null;
  }

  function toggleShowValue() {
    showValue = !showValue;
  }

  // Create modal
  function openCreateModal() {
    createForm = { name: prefix || '', value: '', description: '' };
    modalError = '';
    showCreateModal = true;
  }

  async function handleCreate(e: SubmitEvent) {
    e.preventDefault();
    if (!createForm.name || !createForm.value) {
      modalError = 'Name and value are required';
      return;
    }
    modalLoading = true;
    notice = '';
    modalError = '';
    try {
      // Only send a description where the provider supports it; the binding also
      // drops it server-side for providers that ignore it (#767).
      const description = descriptionEnabled ? createForm.description : '';
      if (immediate) {
        await SecretCreate(createForm.name, createForm.value, description);
        await loadSecrets({ prefix, filter, withValue });
      } else {
        await StagingAdd('secret', createForm.name, createForm.value, '', '', description);
        onstagingchange?.();
      }
      showCreateModal = false;
    } catch (err) {
      modalError = parseError(err);
    } finally {
      modalLoading = false;
    }
  }

  // Edit modal
  function openEditModal() {
    // Edit needs the selected secret's own detail; the button is disabled
    // until it has loaded.
    if (!selectedSecret || !secretDetail) return;
    // Pre-fill the current description so an unchanged edit round-trips it.
    editForm = { name: selectedSecret, value: secretDetail.value, description: secretDetail.description ?? '', baseModifiedAt: secretDetail.baseModifiedAt ?? '' };
    shownDescription = editForm.description;
    keepTags = true;
    modalError = '';
    showEditModal = true;
  }

  async function handleEdit(e: SubmitEvent) {
    e.preventDefault();
    if (!editForm.value) {
      modalError = 'Value is required';
      return;
    }
    modalLoading = true;
    notice = '';
    modalError = '';
    try {
      // Only send a description where the provider supports it; the binding also
      // drops it server-side for providers that ignore it (#767).
      const description = descriptionEnabled ? editForm.description : '';
      if (immediate) {
        await SecretUpdate(editForm.name, editForm.value, description, tagsPerVersion && !keepTags);
        await Promise.all([
          loadSecrets({ prefix, filter, withValue }),
          selectSecret(editForm.name)
        ]);
      } else {
        // Staging an untouched description would replace a staged one, or undo
        // what somebody else changes before the apply.
        const newDescription = description === shownDescription ? '' : description;
        const result = await StagingEdit('secret', editForm.name, editForm.value, '', editForm.baseModifiedAt, '', newDescription);
        notice = stagingNotice('value', result);
        onstagingchange?.();
        // Refresh staging status to update the indicator
        await selectSecret(editForm.name);
      }
      showEditModal = false;
    } catch (err) {
      modalError = parseError(err);
    } finally {
      modalLoading = false;
    }
  }

  // Delete modal
  function openDeleteModal(name: string) {
    deleteTarget = name;
    forceDelete = false;
    modalError = '';
    showDeleteModal = true;
  }

  async function handleDelete() {
    modalLoading = true;
    notice = '';
    modalError = '';
    try {
      if (immediate) {
        await SecretDelete(deleteTarget, forceDelete);
        if (selectedSecret === deleteTarget) {
          closeDetail();
        }
        await loadSecrets({ prefix, filter, withValue });
      } else {
        // Stage delete with recovery window (default 30 days unless force)
        const result = await StagingDelete('secret', deleteTarget, forceDelete, forceDelete ? 0 : 30, '');
        notice = stagingNotice('delete', result);
        onstagingchange?.();
      }
      showDeleteModal = false;
    } catch (err) {
      modalError = parseError(err);
    } finally {
      modalLoading = false;
    }
  }

  // Diff functions
  async function executeDiff() {
    if (!selectedSecret || !diffMode.canCompare) return;

    modalLoading = true;
    modalError = '';
    try {
      const spec1 = `${selectedSecret}#${diffMode.selectedVersions[0]}`;
      const spec2 = `${selectedSecret}#${diffMode.selectedVersions[1]}`;
      diffResult = await SecretDiff(spec1, spec2);
      showDiffModal = true;
    } catch (err) {
      error = parseError(err);
    } finally {
      modalLoading = false;
    }
  }

  function closeDiffModal() {
    showDiffModal = false;
    diffResult = null;
    diffMode.reset();
  }

  // Restore functions
  function openRestoreModal(name: string) {
    restoreTarget = name;
    modalError = '';
    showRestoreModal = true;
  }

  async function handleRestore() {
    modalLoading = true;
    modalError = '';
    try {
      await SecretRestore(restoreTarget);
      showRestoreModal = false;
      await loadSecrets({ prefix, filter, withValue });
    } catch (err) {
      modalError = parseError(err);
    } finally {
      modalLoading = false;
    }
  }

  // Tag functions
  function openTagModal() {
    tagForm = { key: '', value: '' };
    tagError = '';
    showTagModal = true;
  }

  async function handleAddTag(e: SubmitEvent) {
    e.preventDefault();
    if (!selectedSecret || !tagForm.key) {
      tagError = 'Key is required';
      return;
    }
    tagLoading = true;
    notice = '';
    tagError = '';
    try {
      if (immediate) {
        await SecretAddTag(selectedSecret, tagForm.key, tagForm.value);
      } else {
        const result = await StagingAddTag('secret', selectedSecret, tagForm.key, tagForm.value, '');
        notice = stagingNotice('tags', result);
        onstagingchange?.();
      }
      showTagModal = false;
      await selectSecret(selectedSecret);
    } catch (err) {
      tagError = parseError(err);
    } finally {
      tagLoading = false;
    }
  }

  function openRemoveTagModal(key: string) {
    removeTagTarget = key;
    removeTagError = '';
    showRemoveTagModal = true;
  }

  async function handleRemoveTag() {
    if (!selectedSecret || !removeTagTarget) return;
    removeTagLoading = true;
    notice = '';
    removeTagError = '';
    try {
      if (immediate) {
        await SecretRemoveTag(selectedSecret, removeTagTarget);
      } else {
        const result = await StagingRemoveTag('secret', selectedSecret, removeTagTarget, '');
        notice = stagingNotice('tags', result);
        onstagingchange?.();
      }
      showRemoveTagModal = false;
      await selectSecret(selectedSecret);
    } catch (err) {
      removeTagError = parseError(err);
    } finally {
      removeTagLoading = false;
    }
  }

  onMount(async () => {
    await loadSecrets({ prefix, filter, withValue });
    initialLoadDone = true;
  });
</script>

<div class="view-container">
  <div class="filter-bar">
    <input
      type="text"
      class="filter-input prefix-input"
      placeholder="Prefix"
      bind:value={prefix}
      oninput={handlePrefixInput}
    />
    <input
      type="text"
      class="filter-input regex-input"
      placeholder="Filter (regex)"
      bind:value={filter}
      oninput={handleFilterInput}
    />
    <label class="checkbox-label">
      <input type="checkbox" bind:checked={withValue} />
      Show Values
    </label>
    <button class="btn-primary" onclick={() => loadSecrets({ prefix, filter, withValue })} disabled={loading}>
      {loading ? 'Loading...' : 'Refresh'}
    </button>
    <button class="btn-secondary" onclick={openCreateModal}>
      + New
    </button>
    {#if restoreEnabled}
      <button class="btn-secondary btn-restore" onclick={() => openRestoreModal('')}>
        Restore
      </button>
    {/if}
  </div>

  {#if error}
    <div class="error-banner">{error}</div>
  {/if}

  {#if notice}
    <Notice testid="staging-notice" ondismiss={() => notice = ''}>{notice}</Notice>
  {/if}

  <div class="content">
    <div class="list-panel" class:collapsed={selectedSecret !== null}>
      {#if entries.length === 0 && !loading}
        <div class="empty-state">
          No {itemNoun}s found. Try adjusting the prefix filter.
        </div>
      {:else}
        <ul class="item-list">
          {#each entries as entry}
            <li class="item-entry" class:selected={selectedSecret === entry.name}>
              <button class="item-button" onclick={() => selectSecret(entry.name)}>
                <span class="item-name secret">{entry.name}</span>
                {#if entry.value !== undefined}
                  <span class="item-value">{entry.value}</span>
                {/if}
              </button>
            </li>
          {/each}
        </ul>
      {/if}
    </div>

    {#if selectedSecret}
      <div class="detail-panel">
        <div class="detail-header">
          <h3 class="detail-title secret">{selectedSecret}</h3>
          <div class="detail-actions">
            <button class="btn-action-sm" onclick={openEditModal} disabled={!secretDetail}>Edit</button>
            <button class="btn-action-sm btn-danger" onclick={() => selectedSecret && openDeleteModal(selectedSecret)}>Delete</button>
            {#if secretLog.length >= 2}
              <button class="btn-action-sm" class:active={diffMode.active} onclick={diffMode.toggle}>
                {diffMode.active ? 'Cancel' : 'Compare'}
              </button>
            {/if}
            <button class="btn-close" onclick={closeDetail}>
              <CloseIcon />
            </button>
          </div>
        </div>

        {#if stagingEnabled}
          <StagingBanner {stagingStatus} onnavigate={onnavigatetostaging} />
        {/if}

        {#if detailLoading}
          <div class="loading">Loading...</div>
        {:else if secretDetail}
          <div class="detail-content">
            <div class="detail-section">
              <div class="section-header">
                <h4>Current Value</h4>
                <button
                  class="btn-toggle"
                  class:active={showValue}
                  onclick={toggleShowValue}
                  title={showValue ? 'Hide value' : 'Show value'}
                >
                  {#if showValue}
                    <EyeOffIcon />
                    Hide
                  {:else}
                    <EyeIcon />
                    Show
                  {/if}
                </button>
              </div>
              <pre class="value-display" class:masked={!showValue}>{showValue ? formatJsonValue(secretDetail.value) : maskValue(secretDetail.value)}</pre>
            </div>

            <div class="detail-meta">
              <div class="meta-item">
                <span class="meta-label">Version ID</span>
                <span class="meta-value mono">{secretDetail.version}</span>
              </div>
              {#if secretDetail.state}
                <div class="meta-item">
                  <span class="meta-label">State</span>
                  <span class="meta-value">
                    <span class="badge badge-stage">{secretDetail.state}</span>
                  </span>
                </div>
              {:else if (secretDetail.labels || []).length > 0}
                <div class="meta-item">
                  <span class="meta-label">Labels</span>
                  <span class="meta-value">
                    {#each secretDetail.labels || [] as label}
                      <span class="badge badge-stage">{label}</span>
                    {/each}
                  </span>
                </div>
              {/if}
              <div class="meta-item">
                <span class="meta-label">Created</span>
                <span class="meta-value">{formatDate(secretDetail.createdDate)}</span>
              </div>
            </div>

            {#if secretDetail.description}
              <div class="detail-section">
                <h4>Description</h4>
                <p class="description-text">{secretDetail.description}</p>
              </div>
            {/if}

            <!-- Provider-specific, display-only details (e.g. the Secrets Manager
                 ARN), rendered verbatim in backend order. -->
            {#each secretDetail.extra ?? [] as field}
              <div class="detail-section">
                <h4>{field.label}</h4>
                <code class="extra-value">{field.value}</code>
              </div>
            {/each}

            {#if tagsEnabled && !tagsPerVersion}
              <TagList tags={secretDetail.tags} serviceClass="secret" nativeTagName={capability.nativeTagName} {providerName} onadd={openTagModal} onremove={openRemoveTagModal} />
            {/if}

            {#if historyEnabled && secretLog.length > 0}
              <div class="detail-section">
                <div class="section-header-history">
                  <h4>Version History</h4>
                  {#if diffMode.canCompare}
                    <button class="btn-action-sm btn-compare" onclick={executeDiff} disabled={modalLoading}>
                      {modalLoading ? 'Comparing...' : 'Show Diff'}
                    </button>
                  {/if}
                </div>
                {#if diffMode.active}
                  <p class="diff-hint">Select 2 versions to compare</p>
                {/if}
                <ul class="history-list">
                  {#each secretLog as logEntry}
                    <li
                      class="history-item"
                      class:current-secret={logEntry.isCurrent}
                      class:selectable={diffMode.active}
                      class:selected={diffMode.isSelected(logEntry.version)}
                    >
                      {#if diffMode.active}
                        <label class="diff-checkbox">
                          <input
                            type="checkbox"
                            checked={diffMode.isSelected(logEntry.version)}
                            disabled={diffMode.isDisabled(logEntry.version)}
                            onchange={() => diffMode.toggleSelection(logEntry.version)}
                          />
                        </label>
                      {/if}
                      <div class="history-content">
                        <div class="history-header">
                          <span class="history-version mono" title={logEntry.version}>{logEntry.version}</span>
                          {#if logEntry.isCurrent}
                            <span class="badge badge-current">current</span>
                          {/if}
                          <span class="history-date">{formatDate(logEntry.created)}</span>
                        </div>
                        {#if logEntry.state}
                          <div class="history-labels">
                            <span class="badge badge-stage small">{logEntry.state}</span>
                          </div>
                        {:else if (logEntry.labels || []).length > 0}
                          <div class="history-labels">
                            {#each logEntry.labels || [] as label}
                              <span class="badge badge-stage small">{label}</span>
                            {/each}
                          </div>
                        {/if}
                        <pre class="history-value" class:masked={!showValue}>{showValue ? formatJsonValue(logEntry.value) : maskValue(logEntry.value)}</pre>
                        {#if tagsPerVersion && tagsEnabled}
                          <div class="history-tags">
                            <span class="history-tags-label">Tags</span>
                            {#if (logEntry.tags || []).length > 0}
                              {#each logEntry.tags as tag}
                                <span class="tag-item">
                                  <span class="tag-key secret">{tag.key}</span>
                                  <span class="tag-separator">=</span>
                                  <span class="tag-value">{tag.value}</span>
                                  {#if logEntry.isCurrent}
                                    <button class="btn-tag-remove" onclick={() => openRemoveTagModal(tag.key)} title="Remove tag">×</button>
                                  {/if}
                                </span>
                              {/each}
                            {:else}
                              <span class="no-tags-inline">no tags</span>
                            {/if}
                            {#if logEntry.isCurrent}
                              <button class="btn-tag-add-sm" onclick={openTagModal}>+ Add</button>
                            {/if}
                          </div>
                        {/if}
                      </div>
                    </li>
                  {/each}
                </ul>
              </div>
            {/if}
          </div>
        {/if}
      </div>
    {/if}
  </div>
</div>

<!-- Create Modal -->
<Modal title={`New ${ItemNoun}`} show={showCreateModal} onclose={() => showCreateModal = false}>
  <form class="modal-form" onsubmit={handleCreate}>
    {#if modalError}
      <div class="modal-error">{modalError}</div>
    {/if}
    <div class="form-group">
      <label for="secret-name">Name</label>
      <input
        id="secret-name"
        type="text"
        class="form-input"
        bind:value={createForm.name}
        placeholder="my-secret-name"
      />
    </div>
    <div class="form-group">
      <label for="secret-value">Value</label>
      <textarea
        id="secret-value"
        class="form-input form-textarea"
        bind:value={createForm.value}
        placeholder={'{"username": "admin", "password": "secret"}'}
        rows="5"
      ></textarea>
    </div>
    {#if descriptionEnabled}
      <div class="form-group">
        <label for="secret-description">Description</label>
        <input
          id="secret-description"
          type="text"
          class="form-input"
          data-testid="secret-description-input"
          bind:value={createForm.description}
          placeholder="Optional description"
        />
      </div>
    {/if}
    {#if stagingEnabled}
      <label class="checkbox-label immediate-checkbox">
        <input type="checkbox" bind:checked={immediateMode} />
        <span>Apply immediately (skip staging)</span>
      </label>
    {/if}
    <div class="form-actions">
      <button type="button" class="btn-secondary" onclick={() => showCreateModal = false}>Cancel</button>
      <button type="submit" class="btn-primary" disabled={modalLoading}>
        {modalLoading ? (immediate ? 'Creating...' : 'Staging...') : (immediate ? 'Create' : 'Stage')}
      </button>
    </div>
  </form>
</Modal>

<!-- Edit Modal -->
<Modal title={`Edit ${ItemNoun}`} show={showEditModal} onclose={() => showEditModal = false}>
  <form class="modal-form" onsubmit={handleEdit}>
    {#if modalError}
      <div class="modal-error">{modalError}</div>
    {/if}
    <div class="form-group">
      <label for="edit-secret-name">Name</label>
      <input
        id="edit-secret-name"
        type="text"
        class="form-input"
        value={editForm.name}
        disabled
      />
    </div>
    <div class="form-group">
      <label for="edit-secret-value">Value</label>
      <textarea
        id="edit-secret-value"
        class="form-input form-textarea"
        bind:value={editForm.value}
        rows="8"
      ></textarea>
    </div>
    {#if descriptionEnabled}
      <div class="form-group">
        <label for="edit-secret-description">Description</label>
        <input
          id="edit-secret-description"
          type="text"
          class="form-input"
          data-testid="edit-secret-description-input"
          bind:value={editForm.description}
          placeholder="Optional description"
        />
      </div>
    {/if}
    {#if stagingEnabled}
      <label class="checkbox-label immediate-checkbox">
        <input type="checkbox" bind:checked={immediateMode} />
        <span>Apply immediately (skip staging)</span>
      </label>
    {/if}
    {#if immediate && tagsPerVersion}
      <label class="checkbox-label">
        <input type="checkbox" bind:checked={keepTags} />
        <span>Keep tags and content type</span>
      </label>
    {/if}
    <div class="form-actions">
      <button type="button" class="btn-secondary" onclick={() => showEditModal = false}>Cancel</button>
      <button type="submit" class="btn-primary" disabled={modalLoading}>
        {modalLoading ? (immediate ? 'Saving...' : 'Staging...') : (immediate ? 'Save' : 'Stage')}
      </button>
    </div>
  </form>
</Modal>

<!-- Delete Modal -->
<Modal title={`Delete ${ItemNoun}`} show={showDeleteModal} onclose={() => showDeleteModal = false}>
  <div class="modal-confirm">
    {#if modalError}
      <div class="modal-error">{modalError}</div>
    {/if}
    <p>Are you sure you want to delete this {itemNoun}?</p>
    <code class="delete-target secret">{deleteTarget}</code>
    {#if forceDeleteEnabled}
      <label class="checkbox-label force-delete">
        <input type="checkbox" bind:checked={forceDelete} />
        <span>Force delete (skip recovery window)</span>
      </label>
    {/if}
    <p class="warning">
      {#if immediate}
        {#if forceDelete}
          This will permanently delete the {itemNoun} immediately!
        {:else if recoveryWindowEnabled}
          The {itemNoun} will be scheduled for deletion with a recovery window.
        {:else}
          This will delete the {itemNoun}.
        {/if}
      {:else}
        This will stage a delete operation.
      {/if}
    </p>
    {#if stagingEnabled}
      <label class="checkbox-label immediate-checkbox">
        <input type="checkbox" bind:checked={immediateMode} />
        <span>Apply immediately (skip staging)</span>
      </label>
    {/if}
    <div class="form-actions">
      <button type="button" class="btn-secondary" onclick={() => showDeleteModal = false}>Cancel</button>
      <button type="button" class="btn-danger" onclick={handleDelete} disabled={modalLoading}>
        {modalLoading ? (immediate ? 'Deleting...' : 'Staging...') : (immediate ? 'Delete' : 'Stage Delete')}
      </button>
    </div>
  </div>
</Modal>

<!-- Diff Modal -->
<Modal title="Version Comparison" show={showDiffModal} onclose={closeDiffModal}>
  {#if diffResult}
    <DiffDisplay
      oldValue={formatJsonValue(diffResult.oldValue)}
      newValue={formatJsonValue(diffResult.newValue)}
      secret={true}
      oldLabel="Old"
      newLabel="New"
      oldSubLabel={diffResult.oldVersion}
      newSubLabel={diffResult.newVersion}
    />
    <div class="form-actions">
      <button type="button" class="btn-secondary" onclick={closeDiffModal}>Close</button>
    </div>
  {/if}
</Modal>

<!-- Restore Modal -->
<Modal title={`Restore ${ItemNoun}`} show={showRestoreModal} onclose={() => showRestoreModal = false}>
  <div class="modal-form">
    {#if modalError}
      <div class="modal-error">{modalError}</div>
    {/if}
    <p class="restore-info">Restore a previously deleted {itemNoun} that is still within its recovery window.</p>
    <div class="form-group">
      <label for="restore-name">{ItemNoun} Name</label>
      <input
        id="restore-name"
        type="text"
        class="form-input"
        bind:value={restoreTarget}
        placeholder="my-deleted-secret"
      />
    </div>
    <div class="form-actions">
      <button type="button" class="btn-secondary" onclick={() => showRestoreModal = false}>Cancel</button>
      <button type="button" class="btn-primary btn-restore-confirm" onclick={handleRestore} disabled={modalLoading || !restoreTarget}>
        {modalLoading ? 'Restoring...' : 'Restore'}
      </button>
    </div>
  </div>
</Modal>

<!-- Tag Modal -->
<Modal title="Add Tag" show={showTagModal} onclose={() => showTagModal = false}>
  <form class="modal-form" onsubmit={handleAddTag}>
    {#if tagError}
      <div class="modal-error">{tagError}</div>
    {/if}
    <div class="form-group">
      <label for="tag-key">Key</label>
      <input
        id="tag-key"
        type="text"
        class="form-input"
        bind:value={tagForm.key}
        placeholder="tag-key"
      />
    </div>
    <div class="form-group">
      <label for="tag-value">Value</label>
      <input
        id="tag-value"
        type="text"
        class="form-input"
        bind:value={tagForm.value}
        placeholder="tag-value"
      />
    </div>
    {#if stagingEnabled}
      <label class="checkbox-label immediate-checkbox">
        <input type="checkbox" bind:checked={immediateMode} />
        <span>Apply immediately (skip staging)</span>
      </label>
    {/if}
    <div class="form-actions">
      <button type="button" class="btn-secondary" onclick={() => showTagModal = false}>Cancel</button>
      <button type="submit" class="btn-primary" disabled={tagLoading}>
        {tagLoading ? (immediate ? 'Adding...' : 'Staging...') : (immediate ? 'Add Tag' : 'Stage Tag')}
      </button>
    </div>
  </form>
</Modal>

<!-- Remove Tag Modal -->
<Modal title="Remove Tag" show={showRemoveTagModal} onclose={() => showRemoveTagModal = false}>
  <div class="modal-confirm">
    {#if removeTagError}
      <div class="modal-error">{removeTagError}</div>
    {/if}
    <p>Are you sure you want to remove this tag?</p>
    <code class="delete-target secret">{removeTagTarget}</code>
    <p class="warning">{immediate ? 'This action will take effect immediately.' : 'This will stage a tag removal operation.'}</p>
    {#if stagingEnabled}
      <label class="checkbox-label immediate-checkbox">
        <input type="checkbox" bind:checked={immediateMode} />
        <span>Apply immediately (skip staging)</span>
      </label>
    {/if}
    <div class="form-actions">
      <button type="button" class="btn-secondary" onclick={() => showRemoveTagModal = false}>Cancel</button>
      <button type="button" class="btn-danger" onclick={handleRemoveTag} disabled={removeTagLoading}>
        {removeTagLoading ? (immediate ? 'Removing...' : 'Staging...') : (immediate ? 'Remove' : 'Stage Remove')}
      </button>
    </div>
  </div>
</Modal>

<style>
  /* SecretView-specific styles - shared styles are in common.css */

  .section-header-history {
    display: flex;
    align-items: center;
    justify-content: space-between;
    margin-bottom: 12px;
  }

  .section-header-history h4 {
    margin: 0;
    font-size: 12px;
    text-transform: uppercase;
    color: #888;
    letter-spacing: 0.5px;
  }

  .restore-info {
    color: #888;
    font-size: 13px;
    margin: 0 0 16px 0;
  }

  .btn-restore-confirm {
    background: #4caf50;
  }

  .btn-restore-confirm:hover {
    background: #43a047;
  }
</style>
