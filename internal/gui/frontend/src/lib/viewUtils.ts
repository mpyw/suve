/**
 * Shared utility functions for ParamView and SecretView
 */

// Azure App Configuration namespace sentinels, shared by App/Sidebar/ParamView.
// NS_NULL is the null/default namespace (empty string); NS_ALL means "all
// namespaces" (no client-side filter). Both are displayed literally (#425).
export const NS_NULL = '(NULL)';
export const NS_ALL = '*';

/**
 * Mask sensitive values for display
 */
/**
 * Capitalize the first letter, for a capability itemNoun in a title
 * ("setting" -> "Setting").
 */
export function capitalize(word: string): string {
  return word.charAt(0).toUpperCase() + word.slice(1);
}

export function maskValue(value: string): string {
  return '*'.repeat(Math.min(value.length, 32));
}

/**
 * Format ISO date string to locale string
 */
export function formatDate(dateStr: string | undefined): string {
  if (!dateStr) return '-';
  return new Date(dateStr).toLocaleString();
}

/**
 * Format JSON value with pretty printing, or return as-is if not valid JSON
 */
export function formatJsonValue(value: string): string {
  try {
    const parsed = JSON.parse(value);
    return JSON.stringify(parsed, null, 2);
  } catch {
    return value;
  }
}

/**
 * Get operation color class for staging view
 */
export function getOperationColor(operation: string): string {
  switch (operation) {
    case 'create':
      return 'op-create';
    case 'update':
      return 'op-update';
    case 'delete':
      return 'op-delete';
    default:
      return '';
  }
}

/**
 * A debounced runner. Call it with a callback to (re)arm the timer; call
 * `.cancel()` to drop any pending callback — required on component unmount so a
 * pending filter debounce cannot fire a stray call against a newly-selected
 * provider after a `{#key}` remount.
 */
export interface Debouncer {
  (callback: () => void): void;
  cancel: () => void;
}

/**
 * Create a debounced function
 */
export function createDebouncer(delayMs: number = 300): Debouncer {
  let timer: ReturnType<typeof setTimeout> | null = null;

  const run = ((callback: () => void) => {
    if (timer) clearTimeout(timer);
    timer = setTimeout(callback, delayMs);
  }) as Debouncer;

  run.cancel = () => {
    if (timer) {
      clearTimeout(timer);
      timer = null;
    }
  };

  return run;
}

/**
 * Return a binding's result, or throw when it is null. The generated bindings
 * type a Go pointer result as `T | null`, but a binding returns nil only with
 * an error, and the error rejects the call instead.
 */
export function requireResult<T>(result: T | null, binding: string): T {
  if (result === null) {
    throw new Error(`${binding} returned no result`);
  }
  return result;
}

/**
 * The [key, value] pairs of a generated-binding map, whose values are typed
 * optional (`{ [_ in string]?: string }`) although a Go map never holds a
 * missing value.
 */
export function definedEntries(m: { [key: string]: string | undefined }): [string, string][] {
  return Object.entries(m).filter((e): e is [string, string] => e[1] !== undefined);
}

/**
 * Parse error to string message
 */
export function parseError(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

/**
 * What to tell the user when a staging write staged nothing or took back an
 * earlier staged change, in the words of the TUI; '' when it staged the change.
 */
export function stagingNotice(
  kind: 'value' | 'tags' | 'delete',
  result: { name: string; skipped?: boolean; unstaged?: boolean } | null
): string {
  if (!result) return '';
  if (result.unstaged) {
    const text = {
      value: 'Reverted to the base value — change auto-unstaged.',
      tags: 'Reverted to the current tags — change auto-unstaged.',
      delete: 'Removed the staged create — nothing left to delete.',
    }[kind];
    return `${result.name}: ${text}`;
  }
  if (result.skipped) {
    const same = kind === 'tags' ? 'same as the current tags' : 'it matches the current one';
    return `${result.name}: No change — ${same}; nothing staged.`;
  }
  return '';
}
