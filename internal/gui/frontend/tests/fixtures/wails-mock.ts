import { Page } from '@playwright/test';

// ============================================================================
// Type Definitions
// ============================================================================

// The modified time every mocked Show reports, which a staged edit passes back.
export const MOCK_BASE_MODIFIED_AT = '2026-01-02T03:04:05.123456789Z';

export interface Parameter {
  name: string;
  type: 'String' | 'SecureString' | 'StringList';
  value: string;
  // Azure App Configuration namespace (the axis Azure calls a "label"). Empty /
  // omitted is the null/default namespace. Populated into ParamListEntry.namespace
  // by ParamList so the GUI can filter by namespace client-side (#425).
  namespace?: string;
  // Optional human-readable description surfaced by ParamShow. Empty / omitted
  // renders nothing (the detail pane gates on a non-empty value).
  description?: string;
}

export interface Secret {
  name: string;
  value: string;
  // Optional overrides for SecretShow. When omitted, SecretShow synthesizes an
  // AWS-shaped ARN extra field and an ['AWSCURRENT'] label (backward
  // compatible). A provider without these (e.g. an empty arn / empty labels,
  // as Google Cloud and Azure return) drives the presence-gated rendering in
  // SecretView. arn is mock backend data: SecretShow returns it as an "ARN"
  // entry of extra, like the Secrets Manager adapter's Entry.Extra.
  //
  // labels and state are the two independent concepts (#419): AWS Secrets
  // Manager populates labels; Google Cloud + Azure Key Vault populate
  // state (enabled/disabled/destroyed). A version never has both.
  arn?: string;
  labels?: string[];
  state?: string;
  version?: string;
  // Optional human-readable description surfaced by SecretShow. Empty / omitted
  // renders nothing (the detail pane gates on a non-empty value).
  description?: string;
}

export interface Tag {
  key: string;
  value: string;
}

export type StagedOperation = 'create' | 'update' | 'delete';

export type Service = 'param' | 'secret';

export interface StagedEntry {
  name: string;
  operation: StagedOperation;
  value?: string;
  // App Configuration namespace the entry is staged under ('' = null).
  namespace?: string;
  // Optional service classifier. Export/import stamp this onto each entry so a
  // per-service envelope round-trips back into the same service regardless of
  // the name shape (Google Cloud/Azure names carry no leading '/').
  service?: Service;
  // Optional value-type secret flag. When set, StagingDiff stamps it onto the
  // entry's DTO (mirroring the backend's DiffEntry.Secret) so the staging review
  // masks a SecureString param even in the non-secret Param section.
  secret?: boolean;
  // Optional remote-fetch failure. When set, StagingDiff reports the entry as a
  // warning entry carrying only this reason, like DiffUseCase does when the
  // remote read fails for a reason other than not-found.
  diffWarning?: string;
}

export interface StagedTagEntry {
  name: string;
  // App Configuration namespace; empty/omitted is the null/default namespace.
  namespace?: string;
  addTags: Record<string, string>;
  removeTags: Record<string, string>;
  // See StagedEntry.service.
  service?: Service;
}

export interface ParamLogEntry {
  version: number;
  value: string;
  type: string;
  isCurrent: boolean;
  lastModified: string;
}

export interface SecretLogEntry {
  version: string;
  // Two independent concepts (#419): labels for AWS Secrets Manager,
  // state (enabled/disabled/destroyed) for Google Cloud + Azure Key Vault.
  labels?: string[];
  state?: string;
  value: string;
  isCurrent: boolean;
  created: string;
  // Per-version tags (Azure Key Vault only).
  tags?: Tag[];
}

export interface AWSIdentity {
  accountId: string;
  region: string;
  profile: string;
}

// ScopeSelection mirrors the Go binding DTO (internal/gui/app.go). Only the
// fields relevant to the chosen provider are meaningful.
export interface ScopeSelection {
  provider: string;
  projectId: string;
  vaultName: string;
  storeName: string;
  namespace: string;
}

// DetectResult mirrors the Go binding DTO (internal/gui/detect.go).
export interface DetectResult {
  param: string;
  secret: string;
  stage: string;
  paramActive: string[];
  secretActive: string[];
  stageActive: string[];
}

// ServiceCapability / ProviderCapability mirror the Go binding DTOs
// (internal/gui/capability.go). The default values in defaultCapabilities MUST
// stay in lockstep with App.Capabilities() there.
export interface ServiceCapability {
  service: string;
  displayName: string;
  itemNoun: string;
  hasVersionHistory: boolean;
  hasVersionSpecifiers: boolean;
  hasTags: boolean;
  tagsPerVersion: boolean;
  hasRestore: boolean;
  hasStaging: boolean;
  hasForceDelete: boolean;
  hasRecoveryWindow: boolean;
  hasNamespaces: boolean;
  hasDescription: boolean;
  hasValueType: boolean;
  hasRecursiveList: boolean;
  scopeField: string;
  nativeTagName: string;
}

export interface ProviderCapability {
  provider: string;
  displayName: string;
  scopeFields: string[];
  services: ServiceCapability[];
}

// ExportFile is a single-service export envelope in the mock's virtual file
// system (keyed by path). It mirrors the Go file.Envelope: the provider/scope/
// service header stays in the clear, and the payload (entries/tags) is only
// gated by `encrypted` (a passphrase is required to read it back).
export interface ExportFile {
  provider: string;
  scope: string;
  service: Service;
  encrypted: boolean;
  entries: StagedEntry[];
  tags: StagedTagEntry[];
}

export interface MockState {
  baseModifiedAt?: string;
  params: Parameter[];
  secrets: Secret[];
  stagedParam: StagedEntry[];
  stagedSecret: StagedEntry[];
  stagedParamTags: StagedTagEntry[];
  stagedSecretTags: StagedTagEntry[];
  paramTags: Record<string, Tag[]>;
  secretTags: Record<string, Tag[]>;
  // Advanced: version history for diff testing
  paramVersions: Record<string, ParamLogEntry[]>;
  secretVersions: Record<string, SecretLogEntry[]>;
  // AWS Identity
  awsIdentity: AWSIdentity;
  // Virtual file system for export/import, keyed by path. Import tests seed
  // entries here; export writes to state.savePath.
  files: Record<string, ExportFile>;
  // savePath is what StagingPickExportPath returns (a chosen destination path); ''
  // simulates the user cancelling the native Save dialog.
  savePath: string;
  // openPath is what StagingPickImportPath returns (a chosen source path); ''
  // simulates the user cancelling the native Open dialog.
  openPath: string;
  // Provider selection (multi-cloud). Defaults describe an AWS-only environment
  // so existing AWS specs are unaffected.
  initialProvider: string;
  // initialService is the launched service ('param'/'secret', or '' for none),
  // mirroring the Go App.InitialService binding. Drives the initial view.
  initialService: string;
  currentScope: ScopeSelection;
  // envScopes holds the per-provider env-derived scope defaults returned by the
  // EnvScope binding (Go hydrateScope for an ARBITRARY provider). Keyed by
  // provider; only the fields the environment supplies need be set. Defaults
  // empty so specs without a mixed env are unaffected.
  envScopes: Record<string, Partial<ScopeSelection>>;
  detectResult: DetectResult;
  capabilities: ProviderCapability[];
  // Error simulation
  simulateError?: {
    operation: string;
    message: string;
  };
  // Per-service apply failure: when set, StagingApply rejects for exactly this
  // service ('param'/'secret') BEFORE unstaging it, leaving its entries staged.
  // StagingApplyAll rejects as a whole when this service has staged changes,
  // applying nothing (a hard failure such as a store read error).
  stagingApplyFailService?: Service;
  // Staged names whose apply is rejected as a conflict, per service. Without
  // ignoreConflicts, StagingApply for that service and StagingApplyAll for every
  // service return the conflicts and apply nothing, mirroring the backend (#982).
  stagingApplyConflicts?: Partial<Record<Service, string[]>>;
  // Per-service post-apply unstage failure: when set, StagingApply for this
  // service reports each entry/tag as successfully applied but carries an
  // unstageError (the cloud write landed but the staged entry could not be
  // cleared). The bucket is NOT emptied, so the entries remain staged — exactly
  // the drift the GUI must now surface as a warning (#447).
  stagingApplyUnstageErrorService?: Service;
  // What StagingEdit, StagingDelete, StagingAddTag and StagingRemoveTag report
  // instead of staging the change, as the backend does for one without effect.
  stagingOutcome?: { skipped?: boolean; unstaged?: boolean };
  // Why StagingExport could not clear the staging area, which then stays as it is.
  stagingExportClearError?: string;
}

// ============================================================================
// Factory Functions for Test Data
// ============================================================================

/**
 * Create a parameter entry for mock state
 */
export function createParam(
  name: string,
  value: string = 'test-value',
  type: Parameter['type'] = 'String'
): Parameter {
  return { name, type, value };
}

/**
 * Create a secret entry for mock state
 */
export function createSecret(name: string, value: string = 'secret-value'): Secret {
  return { name, value };
}

/**
 * Create a staged value operation (create/update/delete)
 */
export function createStagedValue(
  name: string,
  operation: StagedOperation,
  value?: string
): StagedEntry {
  return { name, operation, value };
}

/**
 * Create a staged tag operation
 */
export function createStagedTags(
  name: string,
  addTags: Record<string, string> = {},
  removeTags: Record<string, string> = {}
): StagedTagEntry {
  return { name, addTags, removeTags };
}

// ============================================================================
// Preset States for Common Test Scenarios
// ============================================================================

/**
 * Default AWS-only scope selection.
 */
export const awsScopeSelection: ScopeSelection = {
  provider: 'aws',
  projectId: '',
  vaultName: '',
  storeName: '',
  namespace: '',
};

/**
 * Default provider detection result describing an AWS-only environment (the
 * single uniquely-active provider across services).
 */
export const awsOnlyDetectResult: DetectResult = {
  param: 'aws',
  secret: 'aws',
  stage: 'aws',
  paramActive: ['aws'],
  secretActive: ['aws'],
  stageActive: ['aws'],
};

/**
 * Static capability descriptor. This MUST stay a verbatim copy of
 * App.Capabilities() in internal/gui/capability.go — dto_contract guards the
 * DTO shape, not these values, so drift here silently diverges the mock from
 * the backend.
 */
export const defaultCapabilities: ProviderCapability[] = [
  {
    provider: 'aws',
    displayName: 'AWS',
    scopeFields: [],
    services: [
      { service: 'param', displayName: 'Parameter Store', itemNoun: 'parameter', hasVersionHistory: true, hasVersionSpecifiers: true, hasTags: true, tagsPerVersion: false, hasRestore: false, hasStaging: true, hasForceDelete: false, hasRecoveryWindow: false, hasNamespaces: false, hasDescription: true, hasValueType: true, hasRecursiveList: true, scopeField: '', nativeTagName: '' },
      { service: 'secret', displayName: 'Secrets Manager', itemNoun: 'secret', hasVersionHistory: true, hasVersionSpecifiers: true, hasTags: true, tagsPerVersion: false, hasRestore: true, hasStaging: true, hasForceDelete: true, hasRecoveryWindow: true, hasNamespaces: false, hasDescription: true, hasValueType: false, hasRecursiveList: false, scopeField: '', nativeTagName: '' },
    ],
  },
  {
    provider: 'googlecloud',
    displayName: 'Google Cloud',
    scopeFields: ['project'],
    services: [
      { service: 'secret', displayName: 'Secret Manager', itemNoun: 'secret', hasVersionHistory: true, hasVersionSpecifiers: true, hasTags: true, tagsPerVersion: false, hasRestore: false, hasStaging: true, hasForceDelete: false, hasRecoveryWindow: false, hasNamespaces: false, hasDescription: true, hasValueType: false, hasRecursiveList: false, scopeField: 'project', nativeTagName: 'labels' },
    ],
  },
  {
    provider: 'azure',
    displayName: 'Azure',
    scopeFields: ['vault', 'store', 'namespace'],
    services: [
      { service: 'param', displayName: 'App Configuration', itemNoun: 'setting', hasVersionHistory: false, hasVersionSpecifiers: false, hasTags: true, tagsPerVersion: false, hasRestore: false, hasStaging: true, hasForceDelete: false, hasRecoveryWindow: false, hasNamespaces: true, hasDescription: false, hasValueType: false, hasRecursiveList: false, scopeField: 'store', nativeTagName: '' },
      { service: 'secret', displayName: 'Key Vault', itemNoun: 'secret', hasVersionHistory: true, hasVersionSpecifiers: true, hasTags: true, tagsPerVersion: true, hasRestore: true, hasStaging: true, hasForceDelete: false, hasRecoveryWindow: false, hasNamespaces: false, hasDescription: false, hasValueType: false, hasRecursiveList: false, scopeField: 'vault', nativeTagName: '' },
    ],
  },
];

export const defaultMockState: MockState = {
  params: [
    createParam('/app/config', 'config-value', 'String'),
    createParam('/app/database/url', 'postgres://localhost', 'SecureString'),
    createParam('/app/api/key', 'secret-api-key', 'SecureString'),
  ],
  secrets: [
    createSecret('my-secret', 'secret-value-1'),
    createSecret('api-credentials', '{"key": "value"}'),
    createSecret('database-password', 'super-secret-password'),
  ],
  stagedParam: [],
  stagedSecret: [],
  stagedParamTags: [],
  stagedSecretTags: [],
  paramTags: {
    '/app/config': [{ key: 'env', value: 'production' }],
  },
  secretTags: {
    'my-secret': [{ key: 'team', value: 'backend' }],
  },
  // Default version history for diff testing
  paramVersions: {
    '/app/config': [
      { version: 3, value: 'config-value', type: 'String', isCurrent: true, lastModified: new Date().toISOString() },
      { version: 2, value: 'old-config-value', type: 'String', isCurrent: false, lastModified: new Date(Date.now() - 86400000).toISOString() },
      { version: 1, value: 'initial-config', type: 'String', isCurrent: false, lastModified: new Date(Date.now() - 172800000).toISOString() },
    ],
  },
  secretVersions: {
    'my-secret': [
      { version: 'v3-current', labels: ['AWSCURRENT'], value: 'secret-value-1', isCurrent: true, created: new Date().toISOString() },
      { version: 'v2-previous', labels: ['AWSPREVIOUS'], value: 'secret-value-old', isCurrent: false, created: new Date(Date.now() - 86400000).toISOString() },
      { version: 'v1-initial', labels: [], value: 'secret-value-initial', isCurrent: false, created: new Date(Date.now() - 172800000).toISOString() },
    ],
  },
  awsIdentity: {
    accountId: '123456789012',
    region: 'ap-northeast-1',
    profile: 'production',
  },
  files: {},
  savePath: '/mock/exports/export.json',
  openPath: '',
  initialProvider: 'aws',
  initialService: '',
  currentScope: awsScopeSelection,
  envScopes: {},
  detectResult: awsOnlyDetectResult,
  capabilities: defaultCapabilities,
};

/**
 * Empty state - no parameters, secrets, or staged changes
 */
export const emptyMockState: Partial<MockState> = {
  params: [],
  secrets: [],
  stagedParam: [],
  stagedSecret: [],
  stagedParamTags: [],
  stagedSecretTags: [],
  paramTags: {},
  secretTags: {},
};

/**
 * State with Param staged changes only
 */
export function createParamStagedState(entries: StagedEntry[]): Partial<MockState> {
  return {
    stagedParam: entries,
    stagedSecret: [],
  };
}

/**
 * State with Secret staged changes only
 */
export function createSecretStagedState(entries: StagedEntry[]): Partial<MockState> {
  return {
    stagedParam: [],
    stagedSecret: entries,
  };
}

/**
 * State with both Param and Secret staged changes
 */
export function createMixedStagedState(
  paramEntries: StagedEntry[],
  secretEntries: StagedEntry[]
): Partial<MockState> {
  return {
    stagedParam: paramEntries,
    stagedSecret: secretEntries,
  };
}

/**
 * State with tag-only staged changes
 */
export function createTagOnlyStagedState(
  paramTags: StagedTagEntry[],
  secretTags: StagedTagEntry[]
): Partial<MockState> {
  return {
    stagedParam: [],
    stagedSecret: [],
    stagedParamTags: paramTags,
    stagedSecretTags: secretTags,
  };
}

/**
 * State with parameter that has multiple tags
 */
export function createMultiTagState(): Partial<MockState> {
  return {
    paramTags: {
      '/app/config': [
        { key: 'env', value: 'production' },
        { key: 'team', value: 'backend' },
        { key: 'project', value: 'suve' },
      ],
    },
    secretTags: {
      'my-secret': [
        { key: 'team', value: 'backend' },
        { key: 'env', value: 'staging' },
      ],
    },
  };
}

/**
 * State with parameters/secrets that have no tags
 */
export function createNoTagsState(): Partial<MockState> {
  return {
    paramTags: {},
    secretTags: {},
  };
}

/**
 * State with multiple parameters for filter testing
 */
export function createFilterTestState(): Partial<MockState> {
  return {
    params: [
      createParam('/prod/app/config', 'prod-config', 'String'),
      createParam('/prod/app/secret', 'prod-secret', 'SecureString'),
      createParam('/prod/database/url', 'prod-db', 'SecureString'),
      createParam('/dev/app/config', 'dev-config', 'String'),
      createParam('/dev/app/secret', 'dev-secret', 'SecureString'),
      createParam('/staging/app/config', 'staging-config', 'String'),
    ],
    secrets: [
      createSecret('prod-api-key', '{"key": "prod-value"}'),
      createSecret('prod-database', 'prod-db-pass'),
      createSecret('dev-api-key', '{"key": "dev-value"}'),
      createSecret('dev-database', 'dev-db-pass'),
      createSecret('staging-api-key', '{"key": "staging-value"}'),
    ],
  };
}

/**
 * State with version history for diff testing
 */
export function createVersionHistoryState(): Partial<MockState> {
  return {
    paramVersions: {
      '/app/config': [
        { version: 3, value: 'current-value-v3', type: 'String', isCurrent: true, lastModified: new Date().toISOString() },
        { version: 2, value: 'previous-value-v2', type: 'String', isCurrent: false, lastModified: new Date(Date.now() - 86400000).toISOString() },
        { version: 1, value: 'initial-value-v1', type: 'String', isCurrent: false, lastModified: new Date(Date.now() - 172800000).toISOString() },
      ],
    },
    secretVersions: {
      'my-secret': [
        { version: 'ver-003', labels: ['AWSCURRENT'], value: '{"current": "v3"}', isCurrent: true, created: new Date().toISOString() },
        { version: 'ver-002', labels: ['AWSPREVIOUS'], value: '{"previous": "v2"}', isCurrent: false, created: new Date(Date.now() - 86400000).toISOString() },
        { version: 'ver-001', labels: [], value: '{"initial": "v1"}', isCurrent: false, created: new Date(Date.now() - 172800000).toISOString() },
      ],
    },
  };
}

/**
 * State with a larger dataset (every provider lists all names in one call)
 */
export function createLargeListState(itemCount: number = 25): Partial<MockState> {
  const params: Parameter[] = [];
  const secrets: Secret[] = [];

  for (let i = 1; i <= itemCount; i++) {
    params.push(createParam(`/app/param-${String(i).padStart(3, '0')}`, `value-${i}`, 'String'));
    secrets.push(createSecret(`secret-${String(i).padStart(3, '0')}`, `secret-value-${i}`));
  }

  return {
    params,
    secrets,
  };
}

/**
 * State that simulates API errors
 */
export function createErrorState(operation: string, message: string): Partial<MockState> {
  return {
    simulateError: { operation, message },
  };
}

/** Default AWS scope key (mirrors provider.AWSScope(...).Key() in the mock). */
export const awsScopeKey = 'aws/123456789012/ap-northeast-1';

/**
 * Seed a single-service export file at path, so an Import flow can read it back.
 * scope defaults to the AWS scope key (a matching scope); pass a different value
 * to exercise the scope-mismatch warning.
 */
export function createImportFileState(
  path: string,
  file: {
    service: Service;
    entries?: StagedEntry[];
    tags?: StagedTagEntry[];
    encrypted?: boolean;
    provider?: string;
    scope?: string;
  }
): Partial<MockState> {
  return {
    openPath: path,
    files: {
      [path]: {
        provider: file.provider ?? 'aws',
        scope: file.scope ?? awsScopeKey,
        service: file.service,
        encrypted: file.encrypted ?? false,
        entries: file.entries ?? [],
        tags: file.tags ?? [],
      },
    },
  };
}

/**
 * State with staged changes ready to export (both services).
 */
export function createStagedForExportState(): Partial<MockState> {
  return {
    stagedParam: [
      createStagedValue('/test/param', 'create', 'new-value'),
    ],
    stagedSecret: [
      createStagedValue('test-secret', 'update', 'updated-value'),
    ],
    savePath: '/mock/exports/export.json',
  };
}

/**
 * State with custom AWS identity
 */
export function createAWSIdentityState(
  accountId: string,
  region: string,
  profile: string = ''
): Partial<MockState> {
  return {
    awsIdentity: { accountId, region, profile },
  };
}

/**
 * State with no AWS identity (simulates no AWS credentials)
 */
export function createNoAWSIdentityState(): Partial<MockState> {
  return {
    awsIdentity: { accountId: '', region: '', profile: '' },
  };
}

// ---- Provider-selection states (multi-cloud) ------------------------------

function emptyScope(provider: string): ScopeSelection {
  return { provider, projectId: '', vaultName: '', storeName: '', namespace: '' };
}

/**
 * Launched into Google Cloud (as `suve googlecloud --gui` would), project
 * prefilled — so the app resolves a ready scope without a prompt.
 */
export function createGoogleCloudState(overrides: Partial<MockState> = {}): Partial<MockState> {
  return {
    initialProvider: 'googlecloud',
    currentScope: { ...emptyScope('googlecloud'), projectId: 'my-project' },
    detectResult: {
      param: '',
      secret: 'googlecloud',
      stage: '',
      paramActive: [],
      secretActive: ['googlecloud'],
      stageActive: [],
    },
    // Google Cloud secret versions are integers and carry no ARN/staging labels;
    // they carry a per-version state (enabled/disabled/destroyed) instead.
    secrets: [
      // gcloud-secret-1 carries a description (the "description" annotation) so a
      // spec can assert the detail view surfaces it (#666 gcloud support).
      { name: 'gcloud-secret-1', value: 'v1', arn: '', labels: [], state: 'enabled', description: 'app credentials' },
      { name: 'gcloud-secret-2', value: 'v2', arn: '', labels: [], state: 'enabled' },
    ],
    secretVersions: {
      'gcloud-secret-1': [
        { version: '2', labels: [], state: 'enabled', value: 'v2', isCurrent: true, created: new Date().toISOString() },
        { version: '1', labels: [], state: 'disabled', value: 'v1', isCurrent: false, created: new Date(Date.now() - 86400000).toISOString() },
      ],
    },
    ...overrides,
  };
}

/**
 * Launched into Azure with vault + store present (as env/CLI would supply),
 * so both Key Vault (secret) and App Configuration (param) mount.
 */
export function createAzureState(overrides: Partial<MockState> = {}): Partial<MockState> {
  return {
    initialProvider: 'azure',
    currentScope: {
      ...emptyScope('azure'),
      vaultName: 'my-vault',
      storeName: 'my-store',
    },
    detectResult: {
      param: 'azure',
      secret: 'azure',
      stage: '',
      paramActive: ['azure'],
      secretActive: ['azure'],
      stageActive: [],
    },
    // App Configuration values are untyped/unversioned; Key Vault has no ARN.
    params: [{ name: 'app/config/key', type: 'String', value: 'v' }],
    // App Configuration tags are writable (azappconfig/v2 GET-merge-PUT), so the
    // param carries a tag to exercise the tag UI.
    paramTags: {
      'app/config/key': [{ key: 'env', value: 'prod' }],
    },
    secrets: [{ name: 'kv-secret', value: 'v', arn: '', labels: [], state: 'enabled', version: 'a1b2c3d4e5f6' }],
    // Key Vault versions are opaque hex ids with no AWS staging labels; they
    // carry a per-version enabled/disabled state instead.
    secretVersions: {
      'kv-secret': [
        { version: 'a1b2c3d4e5f6', labels: [], state: 'enabled', value: 'v', isCurrent: true, created: new Date().toISOString() },
      ],
    },
    ...overrides,
  };
}

/**
 * Azure App Configuration with settings spanning multiple namespaces (the axis
 * Azure calls a "label"): some in the null/default namespace, some in `dev`,
 * some in `prd`. The scope's namespace is left empty (the null/default), so the
 * Namespace dropdown defaults to (NULL). Drives the #425 namespace filter +
 * per-entry namespace display specs.
 */
export function createAzureNamespaceState(overrides: Partial<MockState> = {}): Partial<MockState> {
  return createAzureState({
    params: [
      { name: 'app/config', type: 'String', value: 'null-val', namespace: '' },
      { name: 'app/db', type: 'String', value: 'dev-db', namespace: 'dev' },
      { name: 'app/cache', type: 'String', value: 'dev-cache', namespace: 'dev' },
      { name: 'app/queue', type: 'String', value: 'prd-queue', namespace: 'prd' },
    ],
    paramTags: {},
    ...overrides,
  });
}

/**
 * No explicit initial provider and two providers active → the app must show a
 * selector prompt and preselect nothing.
 */
export function createAmbiguousProviderState(): Partial<MockState> {
  return {
    initialProvider: '',
    currentScope: emptyScope(''),
    detectResult: {
      param: '',
      secret: '',
      stage: '',
      paramActive: ['aws'],
      secretActive: ['googlecloud'],
      stageActive: [],
    },
  };
}

/**
 * No explicit initial provider and nothing active → selector prompt, no crash.
 */
export function createNoActiveProviderState(): Partial<MockState> {
  return {
    initialProvider: '',
    currentScope: emptyScope(''),
    detectResult: {
      param: '',
      secret: '',
      stage: '',
      paramActive: [],
      secretActive: [],
      stageActive: [],
    },
  };
}

/**
 * Read the binding invocations recorded by the mock (see __wailsCalls).
 */
export async function getRecordedCalls(page: Page): Promise<string[]> {
  return page.evaluate(() => ((window as any).__wailsCalls as string[]) ?? []);
}

/**
 * Read the exact ScopeSelection payloads passed to SelectScope.
 */
export async function getSelectScopeCalls(page: Page): Promise<ScopeSelection[]> {
  return page.evaluate(() => ((window as any).__selectScopeCalls as ScopeSelection[]) ?? []);
}

/**
 * Record the arguments of the named bindings. Call after setupWailsMocks and
 * before page.goto: the wrapper init script runs after the mock's, so it wraps
 * the mock methods in place. Read the calls back with getBindingArgs.
 */
export async function recordBindingArgs(page: Page, names: string[]) {
  await page.addInitScript((bindingNames: string[]) => {
    const app = (window as any).go.gui.App;
    const record: Record<string, unknown[][]> = {};
    (window as any).__bindingArgs = record;
    for (const name of bindingNames) {
      const original = app[name];
      record[name] = [];
      app[name] = (...args: unknown[]) => {
        record[name].push(JSON.parse(JSON.stringify(args)));
        return original(...args);
      };
    }
  }, names);
}

/**
 * Read the argument lists recorded for one binding (see recordBindingArgs).
 */
export async function getBindingArgs(page: Page, name: string): Promise<unknown[][]> {
  return page.evaluate((n) => ((window as any).__bindingArgs?.[n] as unknown[][]) ?? [], name);
}

// ============================================================================
// Main Mock Setup Function
// ============================================================================

export async function setupWailsMocks(page: Page, customState?: Partial<MockState>) {
  const state = { ...defaultMockState, baseModifiedAt: MOCK_BASE_MODIFIED_AT, ...customState };

  await page.addInitScript((mockState: MockState) => {
    // Track state changes during test
    const state = JSON.parse(JSON.stringify(mockState));

    // Records binding invocations so specs can assert e.g. that no
    // ResolveScopeTarget network lookup / StagingStatus fires under a non-AWS
    // scope (mount gating).
    const calls: string[] = [];
    (window as any).__wailsCalls = calls;

    // Per-provider staged buckets → staging is scope-isolated (the CLI keys
    // on-disk state by provider.Scope.Key()). The initial flat state seeds the
    // AWS bucket; other providers start empty. Every staging method reads/writes
    // currentBucket(), so switching provider swaps the visible staged set.
    const stagedBuckets: Record<string, {
      param: StagedEntry[];
      secret: StagedEntry[];
      paramTags: StagedTagEntry[];
      secretTags: StagedTagEntry[];
    }> = {};
    function currentBucket() {
      const p = state.currentScope?.provider || 'aws';
      if (!stagedBuckets[p]) {
        stagedBuckets[p] = p === 'aws'
          ? {
              param: state.stagedParam,
              secret: state.stagedSecret,
              paramTags: state.stagedParamTags,
              secretTags: state.stagedSecretTags,
            }
          : { param: [], secret: [], paramTags: [], secretTags: [] };
      }
      return stagedBuckets[p];
    }

    // expectedScopeKey mirrors provider.Scope.Key() PER SERVICE (the #445 fix):
    // Azure param resolves to the App Configuration bucket and Azure secret to
    // the Key Vault bucket — never the combined scope. Used by StagingInspectImportFile
    // (scopeMatches) and StagingExport (the header scope it writes).
    function expectedScopeKey(service: Service): string {
      const s = state.currentScope || {};
      switch (s.provider) {
        case 'googlecloud':
          return `googlecloud/${s.projectId}`;
        case 'azure':
          return service === 'param'
            ? `azure/appconfig/${s.storeName}`
            : `azure/keyvault/${s.vaultName}`;
        default:
          return `aws/${state.awsIdentity.accountId}/${state.awsIdentity.region}`;
      }
    }

    // describeScopeTarget mirrors provider.Scope.Target for the current scope
    // (without the App Configuration namespace, as GetScopeTarget drops it).
    function describeScopeTarget() {
      const s = state.currentScope || {};
      switch (s.provider) {
        case 'aws':
          return {
            segments: [
              { label: 'profile', value: '' },
              { label: 'account', value: '' },
              { label: 'region', value: '' },
            ],
            pending: true,
          };
        case 'googlecloud':
          return { segments: [{ label: 'project', value: s.projectId || '' }], pending: false };
        case 'azure':
          return {
            segments: [
              { label: 'vault', value: s.vaultName || '' },
              { label: 'store', value: s.storeName || '' },
            ],
            pending: false,
          };
        default:
          return { segments: [], pending: false };
      }
    }

    // Expose the virtual export file system so specs can assert what an export
    // wrote (path, header, payload) without a real backend.
    (window as any).__exportFiles = () => state.files;

    // The staged keys of one service that the spec marked as conflicting, as
    // staging.EntryKey.Label() renders them ("name" or "name [namespace]"),
    // sorted by (name, namespace) like the backend.
    function stagedConflicts(service: string): string[] {
      const names = state.stagingApplyConflicts?.[service] ?? [];
      const bucket = currentBucket();
      const staged = service === 'param'
        ? [...bucket.param, ...bucket.paramTags]
        : [...bucket.secret, ...bucket.secretTags];
      const keys = staged
        .filter((s: any) => names.includes(s.name))
        .map((s: any) => ({ name: s.name as string, namespace: (s.namespace ?? '') as string }))
        .sort((a, b) => a.name.localeCompare(b.name) || a.namespace.localeCompare(b.namespace));
      const labels = keys.map((k) => (k.namespace ? `${k.name} [${k.namespace}]` : k.name));
      return [...new Set(labels)];
    }

    // A rejected apply's result: the conflicts and nothing applied.
    function conflictResult(conflicts: string[]): any {
      return {
        serviceName: '',
        entryResults: null,
        tagResults: null,
        conflicts,
        entrySucceeded: 0,
        entryFailed: 0,
        tagSucceeded: 0,
        tagFailed: 0,
      };
    }

    function serviceDisplayName(service: string): string {
      const p = state.currentScope?.provider || 'aws';
      const cap = state.capabilities.find((c: any) => c.provider === p);
      return cap?.services.find((s: any) => s.service === service)?.displayName ?? service;
    }

    // Apply (and unstage) one service's whole bucket.
    function applyServiceBucket(service: string): any {
      const staged = service === 'param' ? currentBucket().param : currentBucket().secret;
      const tagStaged = service === 'param' ? currentBucket().paramTags : currentBucket().secretTags;
      const entryCount = staged.length;
      const tagCount = tagStaged.length;
      // The cloud write landed but clearing the staged entries failed: report
      // each result with an unstageError and leave the bucket populated (#447).
      if (state.stagingApplyUnstageErrorService === service) {
        return {
          serviceName: service,
          entryResults: entryCount > 0 ? staged.map((s: any) => ({ name: s.name, namespace: s.namespace ?? '', status: s.operation === 'delete' ? 'deleted' : 'updated', unstageError: 'keychain locked' })) : null,
          tagResults: tagCount > 0 ? tagStaged.map((t: any) => ({ name: t.name, namespace: t.namespace ?? '', status: 'updated', unstageError: 'keychain locked' })) : null,
          conflicts: null,
          entrySucceeded: entryCount,
          entryFailed: 0,
          tagSucceeded: tagCount,
          tagFailed: 0,
        };
      }
      if (service === 'param') {
        currentBucket().param = [];
        currentBucket().paramTags = [];
      } else {
        currentBucket().secret = [];
        currentBucket().secretTags = [];
      }
      // Mirror the Go backend faithfully: empty slices marshal to null (not
      // []), so the frontend must guard spreads/reads. Returning [] here would
      // hide those bugs (this is exactly how the "Apply All" spread crash
      // slipped past the mock once).
      return {
        serviceName: service,
        entryResults: entryCount > 0 ? staged.map((s: any) => ({ name: s.name, namespace: s.namespace ?? '', status: s.operation === 'delete' ? 'deleted' : 'updated' })) : null,
        tagResults: tagCount > 0 ? tagStaged.map((t: any) => ({ name: t.name, namespace: t.namespace ?? '', status: 'updated' })) : null,
        conflicts: null,
        entrySucceeded: entryCount,
        entryFailed: 0,
        tagSucceeded: tagCount,
        tagFailed: 0,
      };
    }

    const mockApp = {
      // Provider selection / capabilities (multi-cloud)
      DetectProviders: async () => state.detectResult,
      Capabilities: async () => state.capabilities,
      InitialProvider: async () => state.initialProvider,
      InitialService: async () => state.initialService,
      GetCurrentScope: async () => state.currentScope,
      // Per-provider env-derived scope defaults for an ARBITRARY provider,
      // mirroring the Go hydrateScope: only provider-relevant fields carry env
      // values (from state.envScopes), the rest are empty.
      EnvScope: async (p: string) => {
        const env = state.envScopes?.[p] ?? {};
        return {
          provider: p,
          projectId: env.projectId ?? '',
          vaultName: env.vaultName ?? '',
          storeName: env.storeName ?? '',
          namespace: env.namespace ?? '',
        };
      },
      SelectScope: async (sel: any) => {
        calls.push('SelectScope');
        // Record the exact payload so specs can assert it (incl. vault vs store
        // not being swapped). Rejected calls are still recorded (the attempt).
        (window as any).__selectScopeCalls = (window as any).__selectScopeCalls ?? [];
        (window as any).__selectScopeCalls.push(JSON.parse(JSON.stringify(sel)));
        // Runtime-settable failure so a spec can make a *later* SelectScope fail
        // (e.g. after AWS is already active) to test "keep previous scope".
        if (state.simulateError?.operation === 'SelectScope' || (window as any).__forceSelectScopeError) {
          throw new Error(state.simulateError?.message ?? 'scope selection failed');
        }
        // Mirror the backend validation (internal/gui/app.go) so provider-aware
        // specs exercise the same error paths.
        const p = sel?.provider;
        if (p === 'googlecloud') {
          if (!sel.projectId) {
            throw new Error('scope is incomplete: Google Cloud requires the project ID');
          }
        } else if (p === 'azure') {
          if (!sel.vaultName && !sel.storeName) {
            throw new Error('scope is incomplete: Azure requires the App Configuration store name or the Key Vault name');
          }
        } else if (p !== 'aws') {
          throw new Error(`invalid provider: must be 'aws', 'googlecloud', or 'azure': ${JSON.stringify(p)}`);
        }
        // Keep only the provider-relevant fields, matching scopeFromSelection.
        state.currentScope = {
          provider: p,
          projectId: p === 'googlecloud' ? (sel.projectId || '') : '',
          vaultName: p === 'azure' ? (sel.vaultName || '') : '',
          storeName: p === 'azure' ? (sel.storeName || '') : '',
          namespace: p === 'azure' ? (sel.namespace || '') : '',
        };
      },

      // Scope target (the sidebar's "who am I connected to"), mirroring
      // provider.Scope.Target / binding.ResolveTarget: AWS is pending until
      // ResolveScopeTarget answers from the (mock) STS identity; the App
      // Configuration namespace is left to the sidebar's filter dropdown.
      GetScopeTarget: async () => {
        calls.push('GetScopeTarget');
        return describeScopeTarget();
      },
      ResolveScopeTarget: async () => {
        calls.push('ResolveScopeTarget');
        const described = describeScopeTarget();
        if (!described.pending) return described;
        if (state.simulateError?.operation === 'ResolveScopeTarget') {
          throw new Error(state.simulateError.message);
        }
        const id = state.awsIdentity;
        return {
          segments: [
            { label: 'profile', value: id.profile },
            { label: 'account', value: id.accountId },
            { label: 'region', value: id.region },
          ],
          pending: false,
        };
      },

      // Parameter operations
      ParamList: async (prefix: string, _recursive: boolean, withValue: boolean, filter: string) => {
        // Simulate error if configured
        if (state.simulateError?.operation === 'ParamList') {
          throw new Error(state.simulateError.message);
        }

        let filtered = state.params;

        // Apply prefix filter
        if (prefix) {
          filtered = filtered.filter((p: any) => p.name.startsWith(prefix));
        }

        // Apply regex filter
        if (filter) {
          try {
            const regex = new RegExp(filter, 'i');
            filtered = filtered.filter((p: any) => regex.test(p.name));
          } catch {
            // Invalid regex, ignore
          }
        }


        return {
          entries: filtered.map((p: any) => ({
            name: p.name,
            type: p.type,
            secret: p.type === 'SecureString',
            value: withValue ? p.value : undefined,
            namespace: p.namespace ?? (state.currentScope?.namespace ?? '')
          })),
        };
      },
      ParamShow: async (name: string, namespace?: string) => {
        // Record the (name, namespace) the frontend asked for so specs can assert
        // a namespaced App Configuration entry is read under its OWN namespace
        // (the label axis), not the shared read scope's.
        const ns = namespace ?? '';
        (window as any).__paramShowCalls = (window as any).__paramShowCalls ?? [];
        (window as any).__paramShowCalls.push({ name, namespace: ns });
        // Match on (name, namespace): a namespaced setting resolves to its OWN
        // value, never the same-key entry in another namespace. If the name
        // exists only under a DIFFERENT namespace, reject like the real provider
        // ("entry not found") — this is exactly the reported bug when the read
        // was issued under the wrong namespace. A name that exists under no
        // namespace falls back to mock-value so non-namespaced specs are
        // unaffected.
        const exact = state.params.find((p: any) => p.name === name && (p.namespace ?? '') === ns);
        const anyNs = state.params.find((p: any) => p.name === name);
        if (!exact && anyNs) {
          throw new Error(`provider: entry not found: ${name}`);
        }
        const param = exact ?? anyNs;
        const tags = state.paramTags[name] || [];
        const versions = state.paramVersions[name];
        const currentVersion = versions ? versions.find((v: any) => v.isCurrent) : null;
        const showType = param?.type || 'String';
        return {
          name,
          value: param?.value || 'mock-value',
          version: currentVersion?.version || 1,
          type: showType,
          secret: showType === 'SecureString',
          description: param?.description ?? '',
          lastModified: currentVersion?.lastModified || new Date().toISOString(),
          tags,
          baseModifiedAt: state.baseModifiedAt,
        };
      },
      // Only AWS SSM has value types; Azure App Configuration is untyped
      // (empty list hides the frontend Type dropdown).
      // Mirrors the backend: options only for a param service with hasValueType.
      ParamTypeOptions: async () => {
        const param = (state.capabilities as ProviderCapability[])
          .find((c) => c.provider === state.currentScope.provider)
          ?.services.find((sv) => sv.service === 'param');
        return param?.hasValueType ? ['String', 'SecureString', 'StringList'] : [];
      },
      ParamLog: async (name: string, _limit?: number) => {
        // Azure App Configuration is unversioned — mirror the backend, which
        // returns ErrVersioningUnsupported from History (the value must still
        // be viewable; only history is unavailable).
        if (state.currentScope?.provider === 'azure') {
          throw new Error('the Azure App Configuration store does not support versions (no version history)');
        }
        const versions = state.paramVersions[name] || [
          { version: 1, value: 'current', type: 'String', isCurrent: true, lastModified: new Date().toISOString() },
        ];
        return {
          name,
          entries: versions.map((v: any) => ({ ...v, secret: v.type === 'SecureString' })),
        };
      },
      ParamSet: async (name: string, value: string, _type: string, namespace?: string, description?: string) => {
        // Simulate error if configured
        if (state.simulateError?.operation === 'ParamSet') {
          throw new Error(state.simulateError.message);
        }
        // App Configuration keys are per-(name, namespace); match on both so a
        // create under a new namespace doesn't collide with the same key
        // elsewhere. Empty namespace is the null/default.
        const ns = namespace ?? '';
        const desc = description ?? '';
        const existing = state.params.find((p: any) => p.name === name && (p.namespace ?? '') === ns);
        if (existing) {
          existing.value = value;
          // Empty description preserves the existing one (a no-op on update),
          // mirroring the CLI/adapter contract threaded through the binding.
          if (desc) existing.description = desc;
        } else {
          state.params.push({ name, type: 'String', value, namespace: ns, description: desc });
        }
        return { name, version: 2, isCreated: !existing };
      },
      ParamUpdate: async (name: string, value: string, _type: string, namespace?: string, description?: string) => {
        if (state.simulateError?.operation === 'ParamUpdate') {
          throw new Error(state.simulateError.message);
        }
        const existing = state.params.find((p: any) => p.name === name && (p.namespace ?? '') === (namespace ?? ''));
        if (!existing) throw new Error(`parameter not found: ${name}`);
        existing.value = value;
        if (description) existing.description = description;
        return { name, version: 2, isCreated: false };
      },
      ParamDelete: async (name: string) => {
        state.params = state.params.filter((p: any) => p.name !== name);
        return { name };
      },
      ParamDiff: async (spec1: string, spec2: string) => {
        // Parse specs like "/app/config#1" and "/app/config#2"
        const parseSpec = (s: string) => {
          const [name, ver] = s.split('#');
          return { name, version: parseInt(ver) };
        };
        const s1 = parseSpec(spec1);
        const s2 = parseSpec(spec2);
        const versions = state.paramVersions[s1.name] || [];
        const v1 = versions.find((v: any) => v.version === s1.version);
        const v2 = versions.find((v: any) => v.version === s2.version);
        // A SecureString param diff carries secret=true so the diff view masks
        // both sides (mirrors the Go binding's value-type flag — #702).
        const param = state.params.find((p: any) => p.name === s1.name);
        return {
          oldName: s1.name,
          newName: s2.name,
          oldValue: v1?.value || '',
          newValue: v2?.value || '',
          secret: (param?.type || 'String') === 'SecureString',
        };
      },
      ParamAddTag: async (name: string, key: string, value: string) => {
        if (!state.paramTags[name]) state.paramTags[name] = [];
        const existing = state.paramTags[name].find((t: any) => t.key === key);
        if (existing) {
          existing.value = value;
        } else {
          state.paramTags[name].push({ key, value });
        }
        return { name };
      },
      ParamRemoveTag: async (name: string, key: string) => {
        if (state.paramTags[name]) {
          state.paramTags[name] = state.paramTags[name].filter((t: any) => t.key !== key);
        }
        return { name };
      },

      // Secret operations
      SecretList: async (prefix: string, withValue: boolean, filter: string) => {
        // Simulate error if configured
        if (state.simulateError?.operation === 'SecretList') {
          throw new Error(state.simulateError.message);
        }

        let filtered = state.secrets;

        // Apply prefix filter
        if (prefix) {
          filtered = filtered.filter((s: any) => s.name.startsWith(prefix));
        }

        // Apply regex filter
        if (filter) {
          try {
            const regex = new RegExp(filter, 'i');
            filtered = filtered.filter((s: any) => regex.test(s.name));
          } catch {
            // Invalid regex, ignore
          }
        }


        return {
          entries: filtered.map((s: any) => ({
            name: s.name,
            value: withValue ? s.value : undefined
          })),
        };
      },
      SecretShow: async (name: string) => {
        const secret = state.secrets.find((s: any) => s.name === name);
        const tags = state.secretTags[name] || [];
        const arn = secret?.arn !== undefined ? secret.arn : `arn:aws:secretsmanager:us-east-1:123456789:secret:${name}`;
        return {
          name,
          extra: arn ? [{ label: 'ARN', value: arn }] : [],
          version: secret?.version ?? 'v1',
          labels: secret?.labels !== undefined ? secret.labels : ['AWSCURRENT'],
          state: secret?.state ?? '',
          value: secret?.value || 'mock-secret',
          description: secret?.description ?? '',
          createdDate: new Date().toISOString(),
          tags,
          baseModifiedAt: state.baseModifiedAt,
        };
      },
      SecretLog: async (name: string, _limit?: number) => {
        const versions = state.secretVersions[name] || [
          { version: 'v1', labels: ['AWSCURRENT'], value: 'current', isCurrent: true, created: new Date().toISOString() },
        ];
        return {
          name,
          // Mirror the backend: every entry carries a tags array (empty, not
          // undefined) so per-version tag rendering sees the real shape.
          entries: versions.map((v) => ({ ...v, tags: v.tags ?? [] })),
        };
      },
      SecretCreate: async (name: string, value: string, description?: string) => {
        // Simulate error if configured
        if (state.simulateError?.operation === 'SecretCreate') {
          throw new Error(state.simulateError.message);
        }
        state.secrets.push({ name, value, description: description ?? '' });
        return { name, version: 'v1' };
      },
      SecretUpdate: async (name: string, value: string, description?: string) => {
        const existing = state.secrets.find((s: any) => s.name === name);
        if (existing) {
          existing.value = value;
          // Empty description preserves the existing one (a no-op on update).
          if (description) existing.description = description;
        }
        return { name, version: 'v2' };
      },
      SecretDelete: async (name: string, force?: boolean) => {
        const removed = state.secrets.filter((s: any) => s.name === name);
        state.secrets = state.secrets.filter((s: any) => s.name !== name);
        // Soft-delete keeps the secret recoverable; force purges it for good.
        if (!force) {
          (window as any).__softDeleted = (window as any).__softDeleted ?? [];
          (window as any).__softDeleted.push(...removed);
        }
        return { name, deletionDate: new Date().toISOString() };
      },
      SecretDiff: async (spec1: string, spec2: string) => {
        // Parse specs like "my-secret#v1" and "my-secret#v2"
        const parseSpec = (s: string) => {
          const hashIdx = s.lastIndexOf('#');
          if (hashIdx === -1) return { name: s, version: '' };
          return { name: s.substring(0, hashIdx), version: s.substring(hashIdx + 1) };
        };
        const s1 = parseSpec(spec1);
        const s2 = parseSpec(spec2);
        const versions = state.secretVersions[s1.name] || [];
        const v1 = versions.find((v: any) => v.version === s1.version);
        const v2 = versions.find((v: any) => v.version === s2.version);
        return {
          oldName: s1.name,
          oldVersion: s1.version,
          oldValue: v1?.value || '',
          newName: s2.name,
          newVersion: s2.version,
          newValue: v2?.value || '',
        };
      },
      SecretRestore: async (name: string) => {
        // Recover a soft-deleted secret back into the listing (purged ones stay
        // gone). Mirrors RecoverDeletedSecret.
        const soft = ((window as any).__softDeleted ?? []) as any[];
        const idx = soft.findIndex((s) => s.name === name);
        if (idx >= 0) {
          state.secrets.push(soft[idx]);
          soft.splice(idx, 1);
        }
        return { name };
      },
      SecretAddTag: async (name: string, key: string, value: string) => {
        if (!state.secretTags[name]) state.secretTags[name] = [];
        const existing = state.secretTags[name].find((t: any) => t.key === key);
        if (existing) {
          existing.value = value;
        } else {
          state.secretTags[name].push({ key, value });
        }
        return { name };
      },
      SecretRemoveTag: async (name: string, key: string) => {
        if (state.secretTags[name]) {
          state.secretTags[name] = state.secretTags[name].filter((t: any) => t.key !== key);
        }
        return { name };
      },

      // Staging operations
      StagingStatus: async () => {
        calls.push('StagingStatus');
        return {
          param: currentBucket().param,
          secret: currentBucket().secret,
          paramTags: currentBucket().paramTags,
          secretTags: currentBucket().secretTags,
        };
      },
      StagingDiff: async (service: string, _passphrase?: string) => {
        calls.push('StagingDiff');
        if (state.simulateError?.operation === 'StagingDiff') {
          throw new Error(state.simulateError.message);
        }
        const staged = service === 'param' ? currentBucket().param : currentBucket().secret;
        const tagStaged = service === 'param' ? currentBucket().paramTags : currentBucket().secretTags;
        return {
          itemName: service === 'param' ? 'parameter' : 'secret',
          entries: staged.map((s: any) => s.diffWarning ? {
            name: s.name,
            namespace: s.namespace ?? '',
            type: 'warning',
            operation: '',
            warning: s.diffWarning,
            secret: false,
          } : ({
            name: s.name,
            namespace: s.namespace ?? '',
            type: s.operation === 'create' ? 'create' : 'normal',
            operation: s.operation,
            remoteValue: s.operation === 'create' ? '' : 'remote-value',
            remoteIdentifier: s.operation === 'create' ? '' : '#1',
            stagedValue: s.value || '',
            description: '',
            warning: '',
            // Mirror the backend's value-type secret flag: secret-service
            // entries are secret material (the create path leaves it unset —
            // the section-level flag masks those). A per-entry override wins so
            // a SecureString param can be flagged too.
            secret: s.secret ?? (service === 'secret' && s.operation !== 'create'),
          })),
          tagEntries: tagStaged.map((t: any) => ({
            name: t.name,
            namespace: t.namespace ?? '',
            addTags: t.addTags,
            removeTags: t.removeTags,
          })),
        };
      },
      StagingApply: async (service: string, ignoreConflicts?: boolean) => {
        calls.push('StagingApply');
        // Reject for the designated service WITHOUT unstaging it, mirroring the
        // backend turning a hard Execute error into a rejected promise (#477).
        if (state.stagingApplyFailService === service) {
          throw new Error(`staging apply failed for ${service}`);
        }
        const conflicts = ignoreConflicts ? [] : stagedConflicts(service);
        if (conflicts.length > 0) return conflictResult(conflicts);
        return applyServiceBucket(service);
      },
      // The all-service apply: every staged service is conflict-checked before
      // any is applied, so one conflict or hard failure applies nothing (#982).
      StagingApplyAll: async (ignoreConflicts: boolean) => {
        calls.push('StagingApplyAll');
        const services = (['param', 'secret'] as const).filter((svc) => {
          const bucket = currentBucket();
          return svc === 'param'
            ? bucket.param.length + bucket.paramTags.length > 0
            : bucket.secret.length + bucket.secretTags.length > 0;
        });
        if (services.some((svc) => state.stagingApplyFailService === svc)) {
          throw new Error(`staging apply failed for ${state.stagingApplyFailService}`);
        }
        if (!ignoreConflicts) {
          const conflicts = services.flatMap((svc) =>
            stagedConflicts(svc).map((name) => `${serviceDisplayName(svc)}: ${name}`),
          );
          if (conflicts.length > 0) return conflictResult(conflicts);
        }
        const merged = conflictResult([]);
        merged.conflicts = null;
        for (const svc of services) {
          const r = applyServiceBucket(svc);
          merged.entryResults = [...(merged.entryResults ?? []), ...(r.entryResults ?? [])];
          merged.tagResults = [...(merged.tagResults ?? []), ...(r.tagResults ?? [])];
          merged.entrySucceeded += r.entrySucceeded;
          merged.tagSucceeded += r.tagSucceeded;
        }
        if (merged.entryResults?.length === 0) merged.entryResults = null;
        if (merged.tagResults?.length === 0) merged.tagResults = null;
        return merged;
      },
      StagingReset: async (service: string) => {
        if (service === 'param') {
          const count = currentBucket().param.length + currentBucket().paramTags.length;
          currentBucket().param = [];
          currentBucket().paramTags = [];
          return { type: 'all', serviceName: 'param', count };
        } else {
          const count = currentBucket().secret.length + currentBucket().secretTags.length;
          currentBucket().secret = [];
          currentBucket().secretTags = [];
          return { type: 'all', serviceName: 'secret', count };
        }
      },
      StagingAdd: async (service: string, name: string, value: string, namespace?: string) => {
        const staged = service === 'param' ? currentBucket().param : currentBucket().secret;
        // Record the namespace the create targets (App Config only) so specs can
        // assert it; empty/omitted is the null/default namespace.
        staged.push({ name, operation: 'create', value, namespace: namespace ?? '' });
        return { name };
      },
      StagingEdit: async (service: string, name: string, value: string, namespace?: string) => {
        if (state.stagingOutcome) return { name, ...state.stagingOutcome };
        const staged = service === 'param' ? currentBucket().param : currentBucket().secret;
        const ns = namespace ?? '';
        const existing = staged.find((s: any) => s.name === name && (s.namespace ?? '') === ns);
        if (existing) {
          existing.value = value;
        } else {
          staged.push({ name, operation: 'update', value, namespace: ns });
        }
        return { name };
      },
      StagingDelete: async (service: string, name: string, _force?: boolean, _recoveryWindow?: number, namespace?: string) => {
        if (state.stagingOutcome) return { name, ...state.stagingOutcome };
        const staged = service === 'param' ? currentBucket().param : currentBucket().secret;
        staged.push({ name, operation: 'delete', namespace: namespace ?? '' });
        return { name };
      },
      StagingUnstage: async (service: string, name: string, namespace?: string) => {
        const ns = namespace ?? '';
        const sameEntry = (s: any) => s.name === name && (s.namespace ?? '') === ns;
        if (service === 'param') {
          currentBucket().param = currentBucket().param.filter((s: any) => !sameEntry(s));
          currentBucket().paramTags = currentBucket().paramTags.filter((s: any) => !sameEntry(s));
        } else {
          currentBucket().secret = currentBucket().secret.filter((s: any) => !sameEntry(s));
          currentBucket().secretTags = currentBucket().secretTags.filter((s: any) => !sameEntry(s));
        }
        return { name };
      },
      StagingAddTag: async (service: string, name: string, key: string, value: string, namespace?: string) => {
        if (state.stagingOutcome) return { name, ...state.stagingOutcome };
        const tagStaged = service === 'param' ? currentBucket().paramTags : currentBucket().secretTags;
        const ns = namespace ?? '';
        let entry = tagStaged.find((t: any) => t.name === name && (t.namespace ?? '') === ns);
        if (!entry) {
          entry = { name, namespace: ns, addTags: {}, removeTags: {} };
          tagStaged.push(entry);
        }
        entry.addTags[key] = value;
        return { name };
      },
      StagingRemoveTag: async (service: string, name: string, key: string, namespace?: string) => {
        if (state.stagingOutcome) return { name, ...state.stagingOutcome };
        const tagStaged = service === 'param' ? currentBucket().paramTags : currentBucket().secretTags;
        const ns = namespace ?? '';
        let entry = tagStaged.find((t: any) => t.name === name && (t.namespace ?? '') === ns);
        if (!entry) {
          entry = { name, namespace: ns, addTags: {}, removeTags: {} };
          tagStaged.push(entry);
        }
        entry.removeTags[key] = ''; // Value will be fetched from AWS in real implementation
        return { name };
      },
      StagingCancelAddTag: async (service: string, name: string, key: string, namespace?: string) => {
        const tagStaged = service === 'param' ? currentBucket().paramTags : currentBucket().secretTags;
        const ns = namespace ?? '';
        const entry = tagStaged.find((t: any) => t.name === name && (t.namespace ?? '') === ns);
        if (entry) {
          delete entry.addTags[key];
          // Like the backend, a tag entry with nothing left is unstaged.
          if (Object.keys(entry.addTags).length === 0 && Object.keys(entry.removeTags).length === 0) {
            tagStaged.splice(tagStaged.indexOf(entry), 1);
          }
        }
        return { name };
      },
      StagingCancelRemoveTag: async (service: string, name: string, key: string, namespace?: string) => {
        const tagStaged = service === 'param' ? currentBucket().paramTags : currentBucket().secretTags;
        const ns = namespace ?? '';
        const entry = tagStaged.find((t: any) => t.name === name && (t.namespace ?? '') === ns);
        if (entry) {
          delete entry.removeTags[key];
          // Like the backend, a tag entry with nothing left is unstaged.
          if (Object.keys(entry.addTags).length === 0 && Object.keys(entry.removeTags).length === 0) {
            tagStaged.splice(tagStaged.indexOf(entry), 1);
          }
        }
        return { name };
      },
      // Native Save dialog: returns the chosen path, or '' when cancelled.
      StagingPickExportPath: async (_defaultName: string) => {
        if (state.simulateError?.operation === 'StagingPickExportPath') {
          throw new Error(state.simulateError.message);
        }
        return state.savePath;
      },
      // Native Open dialog: returns the chosen path, or '' when cancelled.
      StagingPickImportPath: async () => {
        if (state.simulateError?.operation === 'StagingPickImportPath') {
          throw new Error(state.simulateError.message);
        }
        return state.openPath;
      },
      // Export ONE concrete service to a per-service envelope at path, resolving
      // the header scope per service (#445): Azure param → App Configuration,
      // Azure secret → Key Vault. The working area for that service is cleared
      // unless keep=true.
      StagingExport: async (path: string, service: Service, passphrase: string, keep: boolean) => {
        if (state.simulateError?.operation === 'StagingExport') {
          throw new Error(state.simulateError.message);
        }

        const b = currentBucket();
        const entries = service === 'param' ? b.param : b.secret;
        const tags = service === 'param' ? b.paramTags : b.secretTags;

        if (entries.length === 0 && tags.length === 0) {
          throw new Error('no staged changes to export');
        }

        state.files[path] = {
          provider: state.currentScope?.provider || 'aws',
          scope: expectedScopeKey(service),
          service,
          encrypted: passphrase !== '',
          entries: entries.map((e: any) => ({ ...e, service })),
          tags: tags.map((t: any) => ({ ...t, service })),
        };

        const result = { entryCount: entries.length, tagCount: tags.length, clearError: state.stagingExportClearError };

        if (!keep && !state.stagingExportClearError) {
          if (service === 'param') {
            b.param = [];
            b.paramTags = [];
          } else {
            b.secret = [];
            b.secretTags = [];
          }
        }

        return result;
      },
      // Inspect the plaintext envelope header WITHOUT decoding the payload, so
      // the frontend prompts for a passphrase only when encrypted and warns on a
      // scope/service mismatch.
      StagingInspectImportFile: async (path: string) => {
        if (state.simulateError?.operation === 'StagingInspectImportFile') {
          throw new Error(state.simulateError.message);
        }
        const file = state.files[path];
        if (!file) {
          throw new Error('failed to read export file');
        }
        // Whether the working area for the file's service already holds staged
        // changes; the frontend prompts for merge/overwrite only when true.
        const b = currentBucket();
        const workingHasChanges = file.service === 'param'
          ? (b.param.length > 0 || b.paramTags.length > 0)
          : (b.secret.length > 0 || b.secretTags.length > 0);
        return {
          encrypted: file.encrypted,
          provider: file.provider,
          scope: file.scope,
          service: file.service,
          scopeMatches: file.scope === expectedScopeKey(file.service),
          workingHasChanges,
        };
      },
      // Import ONE concrete service from a per-service envelope into the working
      // area. A service mismatch is a hard error; an encrypted payload needs a
      // passphrase. The working store is resolved per service (#445).
      StagingImport: async (path: string, service: Service, passphrase: string, mode: string, force: boolean) => {
        if (state.simulateError?.operation === 'StagingImport') {
          throw new Error(state.simulateError.message);
        }
        const file = state.files[path];
        if (!file) {
          throw new Error('failed to read export file');
        }
        if (file.service !== service) {
          throw new Error(`import file holds "${file.service}" data but "${service}" was selected`);
        }
        // Mirror the backend provenance guards (#486): a provider mismatch is a
        // hard error (never overridable); a scope mismatch is refused unless force.
        const wantProvider = (state.currentScope || {}).provider || 'aws';
        if (file.provider !== wantProvider) {
          throw new Error(
            `import file provider "${file.provider}" does not match the current provider "${wantProvider}"`);
        }
        if (file.scope !== expectedScopeKey(service) && !force) {
          throw new Error(
            `import file scope "${file.scope}" does not match the current scope "${expectedScopeKey(service)}"`);
        }
        if (file.encrypted && !passphrase) {
          throw new Error('passphrase required for encrypted file');
        }

        const b = currentBucket();
        const existing = service === 'param'
          ? (b.param.length > 0 || b.paramTags.length > 0)
          : (b.secret.length > 0 || b.secretTags.length > 0);

        const merged = mode !== 'overwrite' && existing;

        if (service === 'param') {
          b.param = mode === 'overwrite' ? [...file.entries] : [...b.param, ...file.entries];
          b.paramTags = mode === 'overwrite' ? [...file.tags] : [...b.paramTags, ...file.tags];
        } else {
          b.secret = mode === 'overwrite' ? [...file.entries] : [...b.secret, ...file.entries];
          b.secretTags = mode === 'overwrite' ? [...file.tags] : [...b.secretTags, ...file.tags];
        }

        const entryCount = service === 'param' ? b.param.length : b.secret.length;
        const tagCount = service === 'param' ? b.paramTags.length : b.secretTags.length;

        return { merged, entryCount, tagCount };
      },
      StagingCheckStatus: async (service: string, name: string, namespace?: string) => {
        const staged = service === 'param' ? currentBucket().param : currentBucket().secret;
        const tagStaged = service === 'param' ? currentBucket().paramTags : currentBucket().secretTags;
        const ns = namespace ?? '';
        const hasEntry = staged.some((s: any) => s.name === name && (s.namespace ?? '') === ns);
        const hasTags = tagStaged.some((t: any) => t.name === name && (t.namespace ?? '') === ns);
        return { hasEntry, hasTags };
      },
    };

    // window.go.gui.App is the mock binding table. recordBindingArgs wraps its
    // methods in place, so the transport looks each method up per call.
    (window as any).go = { gui: { App: mockApp } };

    // The app's main.ts installs this as the @wailsio/runtime transport on the
    // Vite dev server. A binding call arrives as object 0 (Call), method 0
    // (CallBinding) with args { methodID, args }. Wails derives methodID as the
    // 32-bit FNV-1a hash of 'github.com/mpyw/suve/internal/gui.App.<Method>'
    // (pkg/application/bindings.go), so the transport hashes each mock method
    // name the same way. A by-name call ({ methodName }) resolves directly.
    // A Go error reaches the frontend as an Error whose message is err.Error(),
    // so a mock that rejects with a string is wrapped the same way.
    const bindingPrefix = 'github.com/mpyw/suve/internal/gui.App.';
    const fnv1a32 = (s: string) => {
      let h = 0x811c9dc5;
      for (const b of new TextEncoder().encode(s)) {
        h = Math.imul(h ^ b, 0x01000193) >>> 0;
      }
      return h;
    };
    (window as any).__suveMockTransport = {
      async call(objectID: number, method: number, _windowName: string, payload: any) {
        if (objectID !== 0 || method !== 0) {
          throw new Error(`unmocked Wails runtime call: object ${objectID}, method ${method}`);
        }
        const app = (window as any).go.gui.App;
        const name = payload?.methodName
          ? String(payload.methodName).slice(bindingPrefix.length)
          : Object.keys(app).find((k) => fnv1a32(bindingPrefix + k) === payload?.methodID);
        const fn = name ? app[name] : undefined;
        if (typeof fn !== 'function') {
          throw new Error(`unmocked binding: ${payload?.methodName ?? payload?.methodID}`);
        }
        try {
          return await fn(...(payload?.args ?? []));
        } catch (e) {
          throw typeof e === 'string' ? new Error(e) : e;
        }
      },
    };
  }, state);
}

// ============================================================================
// Test Helpers
// ============================================================================

/**
 * Wait for the item list to be ready after navigation/refresh
 */
export async function waitForItemList(page: Page) {
  await page.waitForSelector('.item-list');
}

/**
 * Wait for the view to be loaded (works even when list is empty)
 */
export async function waitForViewLoaded(page: Page) {
  // Wait for the filter bar which is always present even when list is empty
  await page.waitForSelector('.filter-bar');
}

/**
 * Navigate to a specific view.
 *
 * Accepts the capability display names surfaced by the provider-aware sidebar
 * (the cloud product names) plus 'Staging', so provider-switching specs can
 * target the right service button regardless of provider.
 */
export type NavLabel =
  | 'Staging'
  | 'Parameter Store'
  | 'Secrets Manager'
  | 'Secret Manager'
  | 'Key Vault'
  | 'App Configuration';

export async function navigateTo(page: Page, view: NavLabel) {
  // Scope to the sidebar nav so a capability label (e.g. "Secrets Manager") does
  // not collide with item names that contain the same word (e.g. "my-secret").
  await page.locator('.nav').getByRole('button', { name: new RegExp(view, 'i') }).click();
}

/**
 * Click on an item by its name (more reliable than nth())
 */
export async function clickItemByName(page: Page, name: string) {
  await page.locator('.item-button').filter({ hasText: name }).click();
}

/**
 * Open the create modal for parameters or secrets
 */
export async function openCreateModal(page: Page) {
  await page.getByRole('button', { name: '+ New' }).click();
}

/**
 * Close any open modal by clicking Cancel
 */
export async function closeModal(page: Page) {
  await page.getByRole('button', { name: 'Cancel' }).click();
}
