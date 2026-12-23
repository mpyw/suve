// The Store is the unit this package is named for (package file = the
// file-based store); file.StoreSetWarnWriter-style prefixes would only stutter,
// and SetWarnWriter is spelled from outside the package.
//declscope:core

// Package file provides file-based staging storage.
// This package implements StateIO interface for drain/persist commands.
//
// Working (staging-area) state is scope-keyed and split per service:
//
//	~/.suve/staging/{scope.Key()}/param.json    (working, param service)
//	~/.suve/staging/{scope.Key()}/secret.json   (working, secret service)
//
// Working files are encrypted with the keychain-resolved data key (raw-key v2).
// Plaintext/legacy files remain readable. A path-based single-file mode is
// retained for testing.
package file

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/gofrs/flock"
	"github.com/mattn/go-isatty"

	"github.com/mpyw/suve/internal/provider"
	"github.com/mpyw/suve/internal/staging"
	"github.com/mpyw/suve/internal/staging/store"
	"github.com/mpyw/suve/internal/staging/store/file/internal/crypt"
	"github.com/mpyw/suve/internal/staging/store/file/internal/keyprovider"
)

const (
	baseDirName = ".suve"
	stagingDir  = "staging"

	// envAllowPlaintext names the env var that, when set to a truthy value, lets
	// the working store write UNENCRYPTED staging state in a non-interactive
	// session (see writeFile). It is the explicit opt-in for automation that
	// genuinely cannot provide a key; SUVE_STAGING_KEY (which actually encrypts)
	// is preferred.
	envAllowPlaintext = "SUVE_STAGING_ALLOW_PLAINTEXT"
)

// ErrPlaintextConsentRequired is returned when the working store would write
// unencrypted staging state in a non-interactive session without the operator
// having opted in. It is exported so callers can errors.Is against it.
//
//declscope:ignore overexported // a sentinel error stays exported with the rest of its family, for errors.Is
var ErrPlaintextConsentRequired = errors.New(
	"refusing to write unencrypted staging state in a non-interactive session: " +
		"no staging encryption key is available. Set SUVE_STAGING_KEY (base64 32-byte key) " +
		"to encrypt — recommended — or " + envAllowPlaintext + "=1 to store it unencrypted")

// fileMu protects concurrent access to the state files within a process.
//
//nolint:gochecknoglobals // process-wide mutex for file access synchronization
var fileMu sync.Mutex

// Hooks for testing - these allow tests to inject errors.
//
//nolint:gochecknoglobals // test hook for dependency injection
var userHomeDirFunc = os.UserHomeDir

// resolveKeyFunc resolves the working-store data key. Overridable for testing.
//
//nolint:gochecknoglobals // test hook for dependency injection
var resolveKeyFunc = keyprovider.Resolve

// mintKeyFunc mints and stores a new working-store data key. Overridable for
// testing.
//
//nolint:gochecknoglobals // test hook for dependency injection
var mintKeyFunc = keyprovider.Mint

// plaintextWarnOnce ensures the plaintext fallback warning is emitted only once
// per process.
//
//nolint:gochecknoglobals // process-wide one-time warning guard.
var plaintextWarnOnce sync.Once

// warnWriter is the sink for the one-time plaintext-storage warning. It defaults
// to os.Stderr, which is correct for plain CLI use. A full-screen frontend that
// owns the terminal (the TUI's alt-screen) redirects it via SetWarnWriter so a
// raw mid-render write cannot corrupt its display, then surfaces the collected
// text after it exits. warnWriterMu guards it against the store's async callers.
//
//nolint:gochecknoglobals // process-wide, deliberately mutable warning sink.
var (
	warnWriter   io.Writer = os.Stderr
	warnWriterMu sync.Mutex
)

// SetWarnWriter redirects the one-time plaintext-storage warning to w and returns
// the previous writer so the caller can restore it. A frontend that owns the
// terminal (the TUI) swaps in a buffer for the program's lifetime, then restores
// os.Stderr and flushes the buffer once the screen is back — preventing the raw
// warning write from landing in the middle of an alt-screen frame (which
// corrupts the display, e.g. in a keychain-less cloud shell where the plaintext
// fallback always fires). Safe to call concurrently with the store's warners.
func SetWarnWriter(w io.Writer) io.Writer {
	warnWriterMu.Lock()
	defer warnWriterMu.Unlock()

	prev := warnWriter
	warnWriter = w

	return prev
}

// isInteractiveFunc reports whether the process is attached to an interactive
// terminal. It gates the unencrypted-write guard: an interactive session keeps
// the historical warn-and-proceed behavior, while a non-interactive one
// (CI/pipes/GUI) must opt in explicitly. Keyed on stdin being a TTY, matching
// how the CLI gates its other prompts. Overridable for testing.
//
//nolint:gochecknoglobals // test hook for dependency injection
var isInteractiveFunc = func() bool {
	return isatty.IsTerminal(os.Stdin.Fd())
}

// lookupEnvFunc reads process environment. Overridable so tests can drive the
// plaintext-consent env var without mutating the real environment.
//
//nolint:gochecknoglobals // test hook for dependency injection
var lookupEnvFunc = os.LookupEnv

// Store manages the staging state using the filesystem.
// It implements StateIO interface for drain/persist operations.
//
// It operates in one of two modes:
//   - Split (working) mode: stateDir is set and stateFilePath is empty. State
//     is split into param.json / secret.json under stateDir; service=="" ops
//     iterate the scope's supported services.
//   - Single-file mode: stateFilePath is set. The whole state lives in one file
//     (retained for path-based tests).
type Store struct {
	// stateDir is the scope directory for split (working) mode.
	stateDir string
	// stateFilePath is the single file path for single-file mode.
	stateFilePath string
	// scope drives supported-service iteration for service=="" operations.
	scope provider.Scope

	passphrase string
	// key, when non-nil, is a 32-byte AES-256 key used for raw-key (v2)
	// encryption of the working store. It takes precedence over passphrase.
	key []byte
	// plaintextFallback marks a WORKING store that resolved no encryption key and
	// fell back to unencrypted storage. It is what distinguishes this dangerous
	// case from a deliberately plaintext export envelope (empty passphrase), so
	// the unencrypted-write guard in writeFile only fires for the former.
	plaintextFallback bool
}

// scopeDir returns the scope directory ~/.suve/staging/{scope.Key()}.
func scopeDir(scope provider.Scope) (string, error) {
	homeDir, err := userHomeDirFunc()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}

	return filepath.Join(homeDir, baseDirName, stagingDir, scope.Key()), nil
}

// NewWorkingStore creates the working staging-area Store (split param.json /
// secret.json under the scope directory) with its encryption key resolved via
// the key provider fallback chain:
// SUVE_STAGING_KEY env var -> OS keychain (get-or-create) -> plaintext.
//
// When falling back to plaintext, a one-time warning is emitted to stderr.
// This is the constructor to use for all working-area operations
// (stage add/edit/delete/status/diff/apply/reset and the working side of
// export/import).
func NewWorkingStore(scope provider.Scope) (*Store, error) {
	s, err := newStore(scope)
	if err != nil {
		return nil, err
	}

	// Serialize key resolution and minting across processes. Without it, two
	// concurrent first runs both observe an empty keychain, each mints a
	// different random key, and the second overwrites the first in the keychain
	// — leaving state written under the first key permanently undecryptable.
	// The key lives in ONE keychain slot shared by every scope, so the lock must
	// be global too (keyLock): a per-scope lock would let the GUI on one scope
	// and the CLI on another both mint. Holding it across Resolve/needsMint/Mint
	// makes the loser observe the winner's freshly stored key via Resolve
	// instead of minting its own. The scope lock is then taken inside it (always
	// in that order) so the encrypted-state guard below reads a stable scope.
	defer keyLock()()
	defer s.lock()()

	key, plaintext, needsMint, err := resolveKeyFunc()
	if err != nil {
		// A hard keychain failure (as opposed to a genuinely absent keyring
		// backend or a bad SUVE_STAGING_KEY) is fatal ONLY when encrypted state
		// already exists: reading it needs the key, so the real keychain cause
		// must be surfaced instead of letting a nil key later fail with a
		// misleading "wrong passphrase" error. With no encrypted state yet, the
		// tool stays usable via the documented plaintext fallback (e.g. on
		// headless CI without a keyring), warning the user once.
		if _, ok := errors.AsType[*keyprovider.KeychainUnavailableError](err); ok {
			guardErr, checkErr := s.guardKeyLossWithEncryptedState(err)
			if checkErr != nil {
				return nil, checkErr
			}

			if guardErr != nil {
				return nil, guardErr
			}

			warnPlaintextOnce(err)

			s.plaintextFallback = true

			return s, nil
		}

		return nil, fmt.Errorf("failed to resolve staging encryption key: %w", err)
	}

	if needsMint {
		// The keychain is reachable but empty. Minting a replacement key when
		// encrypted state already exists would leave that state undecryptable
		// AND silently overwrite the (lost) key, masking the real cause behind a
		// later "wrong passphrase or corrupted data" error. Refuse to mint in
		// that case; otherwise this is a genuine first run.
		guardErr, checkErr := s.guardKeyLossWithEncryptedState(keyprovider.ErrKeychainKeyNotFound)
		if checkErr != nil {
			return nil, checkErr
		}

		if guardErr != nil {
			return nil, guardErr
		}

		key, err = mintKeyFunc()
		if err != nil {
			return nil, fmt.Errorf("failed to resolve staging encryption key: %w", err)
		}
	}

	if plaintext {
		// No key is available on this platform. Falling back to plaintext is only
		// safe when no encrypted state exists yet; otherwise reading that state
		// needs a key, so hard-fail with the real cause instead of silently
		// degrading (mirrors the keychain-unavailable and lost-key branches above).
		guardErr, checkErr := s.guardKeyLossWithEncryptedState(keyprovider.ErrNoKeyAvailable)
		if checkErr != nil {
			return nil, checkErr
		}

		if guardErr != nil {
			return nil, guardErr
		}

		warnPlaintextOnce(nil)

		s.plaintextFallback = true

		return s, nil
	}

	s.key = key

	return s, nil
}

// newStore creates a new split (working) file Store for the given scope.
// State is stored under ~/.suve/staging/{scope.Key()}/ split into
// param.json and secret.json. No encryption key is configured; use
// NewWorkingStore for the encrypted working store.
func newStore(scope provider.Scope) (*Store, error) {
	dir, err := scopeDir(scope)
	if err != nil {
		return nil, err
	}

	return &Store{
		stateDir: dir,
		scope:    scope,
	}, nil
}

// guardKeyLossWithEncryptedState reports whether the working store must hard-fail
// because the encryption key is unavailable (a hard keychain failure or a lost
// keychain entry, given by cause) while encrypted state already exists on disk.
// When encrypted state exists it returns the explanatory error to surface (so
// the real cause reaches the user instead of a later misleading decryption
// failure); otherwise guardErr is nil and the caller may proceed (plaintext
// fallback or a first-run mint). checkErr is non-nil only when the encryption
// probe itself failed.
func (s *Store) guardKeyLossWithEncryptedState(cause error) (guardErr, checkErr error) {
	encrypted, err := s.IsEncrypted()
	if err != nil {
		return nil, fmt.Errorf("failed to check staging state encryption: %w", err)
	}

	if encrypted {
		return fmt.Errorf(
			"cannot access the staging encryption key while encrypted state exists: %w", cause), nil
	}

	return nil, nil
}

// warnPlaintextOnce emits the unencrypted-storage warning once per process. When
// cause is non-nil (a hard keychain failure that degraded to plaintext), the
// underlying keychain error is included so the operator can diagnose it.
func warnPlaintextOnce(cause error) {
	plaintextWarnOnce.Do(func() {
		msg := "warning: staging state is stored UNENCRYPTED; " +
			"set SUVE_STAGING_KEY or enable an OS keychain to encrypt"
		if cause != nil {
			msg += "\nwarning: " + cause.Error()
		}

		// Write through the redirectable sink (default os.Stderr) so a
		// full-screen frontend can capture it instead of having it corrupt the
		// display; this low-level store package still avoids depending on the
		// cli/output package.
		warnWriterMu.Lock()
		w := warnWriter
		warnWriterMu.Unlock()

		//nolint:forbidigo // low-level store writes to its own sink, not cli/output
		_, _ = fmt.Fprintln(w, msg)
	})
}

// plaintextWithKeyWarned records the working-store files already reported by
// warnPlaintextWithKey, so each is reported once per process.
//
//nolint:gochecknoglobals // process-wide one-time warning guard.
var plaintextWithKeyWarned sync.Map

// warnPlaintextWithKey reports, once per file and process, an unencrypted
// working-store file read while an encryption key is configured. The file is
// still read (a store that ran without a key before stays usable, and the next
// write encrypts it), but suve did not write it that way itself since the key
// was configured, so it may have been planted: the user should check it.
func warnPlaintextWithKey(path string) {
	if _, loaded := plaintextWithKeyWarned.LoadOrStore(path, struct{}{}); loaded {
		return
	}

	warnWriterMu.Lock()
	w := warnWriter
	warnWriterMu.Unlock()

	//nolint:forbidigo // low-level store writes to its own sink, not cli/output
	_, _ = fmt.Fprintf(w, "warning: staging file %s is not encrypted although an encryption key is configured; "+
		"it is encrypted on the next write. If you did not stage these changes, check them with `stage status` "+
		"and discard them with `stage reset`\n", path)
}

// plaintextConsentGranted reports whether envAllowPlaintext opts the caller in
// to unencrypted staging writes. Parsed leniently: unset/empty is false, a
// parseable bool is honored (so "0"/"false" stay off), and any other non-empty
// value counts as consent.
func plaintextConsentGranted() bool {
	v, ok := lookupEnvFunc(envAllowPlaintext)
	if !ok || v == "" {
		return false
	}

	if b, err := strconv.ParseBool(v); err == nil {
		return b
	}

	return true
}

// NewStoreWithPath creates a new single-file Store with a custom state file path.
// This is primarily for testing.
func NewStoreWithPath(path string) *Store {
	return &Store{stateFilePath: path}
}

// newStoreWithPassphrase creates a new split (working) file Store for the given
// scope with a passphrase for encryption. Primarily for testing.
func newStoreWithPassphrase(scope provider.Scope, passphrase string) (*Store, error) {
	s, err := newStore(scope)
	if err != nil {
		return nil, err
	}

	s.passphrase = passphrase

	return s, nil
}

// SetPassphrase sets the passphrase for encryption/decryption.
// This is primarily for testing.
func (s *Store) SetPassphrase(passphrase string) {
	s.passphrase = passphrase
}

// isSplit reports whether the store operates in split (per-service) mode.
func (s *Store) isSplit() bool {
	return s.stateFilePath == ""
}

// servicePath returns the per-service file path in split mode.
func (s *Store) servicePath(service staging.Service) string {
	return filepath.Join(s.stateDir, string(service)+".json")
}

// pathFor returns the file path backing the given service. In split mode this
// is the per-service file; in single-file mode it is the single state file.
func (s *Store) pathFor(service staging.Service) string {
	if s.isSplit() {
		return s.servicePath(service)
	}

	return s.stateFilePath
}

// lockFileName is the per-scope-directory advisory lockfile used to serialize
// read-modify-write cycles across processes.
const lockFileName = ".lock"

// lock acquires the process-wide mutex and, best-effort, an exclusive OS file
// lock (flock) on the scope's lockfile, then returns the release function
// (intended for `defer s.lock()()`).
//
// The file lock makes a read-file → modify → write-file cycle atomic across
// concurrent processes (two CLI invocations, or the CLI and the GUI) — without
// it, the process-wide mutex alone let two processes interleave and the last
// writer silently dropped the other's newly staged entry. A rare failure to
// create or acquire the file lock degrades to process-mutex-only rather than
// failing the operation.
func (s *Store) lock() func() {
	fileMu.Lock()

	lockPath := s.lockPath()

	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil { //nolint:mnd // owner-only directory
		return fileMu.Unlock
	}

	fl := flock.New(lockPath)
	if err := fl.Lock(); err != nil {
		return fileMu.Unlock
	}

	return func() {
		_ = fl.Unlock()
		fileMu.Unlock()
	}
}

// keyLockFileName is the advisory lockfile at the staging root that serializes
// the working-store data-key Resolve/Mint sequence across processes and scopes.
const keyLockFileName = ".keylock"

// keyLock acquires, best-effort, an exclusive OS file lock on the staging-root
// key lockfile (~/.suve/staging/.keylock) and returns the release function
// (intended for `defer keyLock()()`). The data key is global (one keychain
// slot), so minting it must be serialized across every scope, not per scope
// directory. Callers take it before any scope lock. Like lock, a failure to
// create or acquire the file degrades to no cross-process lock rather than
// failing the operation; within one process fileMu (taken by lock) still
// serializes the sequence.
func keyLock() func() {
	homeDir, err := userHomeDirFunc()
	if err != nil {
		return func() {}
	}

	dir := filepath.Join(homeDir, baseDirName, stagingDir)
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:mnd // owner-only directory
		return func() {}
	}

	fl := flock.New(filepath.Join(dir, keyLockFileName))
	if err := fl.Lock(); err != nil {
		return func() {}
	}

	return func() { _ = fl.Unlock() }
}

// lockPath returns the advisory lockfile path: the scope directory's .lock in
// split (working) mode, or a sibling .lock next to the state file in
// single-file mode.
func (s *Store) lockPath() string {
	if s.isSplit() {
		return filepath.Join(s.stateDir, lockFileName)
	}

	return filepath.Join(filepath.Dir(s.stateFilePath), lockFileName)
}

// servicesFor returns the services to operate on for the given service filter.
// An empty filter expands to the scope's supported services in split mode. A
// single-file store has no scope, so it spans every service the file can hold.
func (s *Store) servicesFor(service staging.Service) []staging.Service {
	switch {
	case service != "":
		return []staging.Service{service}
	case !s.isSplit():
		return []staging.Service{staging.ServiceParam, staging.ServiceSecret}
	default:
		return staging.SupportedServices(s.scope)
	}
}

// readFile reads and decrypts the state from the given file path.
// If the file does not exist, an empty state is returned.
func (s *Store) readFile(path string) (*staging.State, error) {
	data, err := os.ReadFile(path) //nolint:gosec // path is internal, not user input
	if err != nil {
		if os.IsNotExist(err) {
			return staging.NewEmptyState(), nil
		}

		return nil, fmt.Errorf("failed to read state file: %w", err)
	}

	// A trimmed-empty file (zero bytes or only whitespace) is treated like a
	// missing file: an external truncation or an editor leaving an empty file
	// behind must not hard-fail every command with a parse error. Genuinely
	// non-empty garbage still surfaces a corruption error below.
	if len(bytes.TrimSpace(data)) == 0 {
		return staging.NewEmptyState(), nil
	}

	// Decrypt if encrypted. Reading an unencrypted (plaintext/legacy) file is
	// always allowed so migration from an older/plaintext state works, but with
	// a key configured it is reported (see warnPlaintextWithKey).
	if !crypt.IsEncrypted(data) && s.key != nil {
		warnPlaintextWithKey(path)
	}

	if crypt.IsEncrypted(data) {
		switch {
		case s.key != nil:
			data, err = crypt.DecryptWithKey(data, s.key, s.rawKeyAAD(path))
		case s.passphrase != "":
			data, err = crypt.Decrypt(data, s.passphrase)
		default:
			return nil, crypt.ErrDecryptionFailed
		}

		if err != nil {
			return nil, err
		}
	}

	var state staging.State
	if err := json.Unmarshal(data, &state); err != nil {
		// A too-old on-disk layout is intentionally not migrated: it decodes as an
		// empty state and the stale working area is silently reset (the diagnostic
		// only matters to an importer, not to this migration path).
		if errors.Is(err, staging.ErrStateVersionTooOld) {
			return staging.NewEmptyState(), nil
		}

		return nil, fmt.Errorf("failed to parse state file: %w", err)
	}

	// Initialize maps if nil
	initializeStateMaps(&state)

	return &state, nil
}

// rawKeyAAD is the associated data a raw-key (keychain / SUVE_STAGING_KEY)
// ciphertext is bound to: the scope key and the file name (param.json or
// secret.json, i.e. the service). A working file copied to another scope
// directory, or swapped with the other service's file, then fails to decrypt
// instead of being read as that scope's or service's staged changes.
func (s *Store) rawKeyAAD(path string) []byte {
	return []byte("suve-staging\x00" + s.scope.Key() + "\x00" + filepath.Base(path))
}

// writeFile writes the state to the given file path.
// If the state is empty, the file is removed instead.
func (s *Store) writeFile(path string, state *staging.State) error {
	// Ensure directory exists
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:mnd // owner-only directory permissions
		return fmt.Errorf("failed to create state directory: %w", err)
	}

	// Check if there are any staged changes
	if state.IsEmpty() {
		// Remove file if no staged changes
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("failed to remove empty state file: %w", err)
		}

		return nil
	}

	// staging.State implements json.Marshaler (MarshalJSON), emitting its
	// EntryKey-keyed maps as arrays of (name, namespace) records — the EntryKey is
	// never marshaled as a raw map key, so errchkjson's static "unsupported map
	// key" warning is a false positive here.
	data, err := json.MarshalIndent(state, "", "  ") //nolint:errchkjson // State has a custom MarshalJSON
	if err != nil {
		return fmt.Errorf("failed to marshal state: %w", err)
	}

	// Encrypt: prefer the raw key (v3) when configured, else fall back to the
	// passphrase (v1); otherwise write plaintext.
	switch {
	case s.key != nil:
		data, err = crypt.EncryptWithKey(data, s.key, s.rawKeyAAD(path))
		if err != nil {
			return fmt.Errorf("failed to encrypt state: %w", err)
		}
	case s.passphrase != "":
		data, err = crypt.Encrypt(data, s.passphrase)
		if err != nil {
			return fmt.Errorf("failed to encrypt state: %w", err)
		}
	case s.plaintextFallback && !isInteractiveFunc() && !plaintextConsentGranted():
		// A working store with no key, about to persist secrets UNENCRYPTED, in a
		// non-interactive session (CI/pipes/GUI) without an explicit opt-in. An
		// interactive run keeps the historical warn-and-proceed; automation must
		// choose encryption (SUVE_STAGING_KEY) or consent (envAllowPlaintext).
		return ErrPlaintextConsentRequired
	}

	if err := writeFileAtomic(path, data); err != nil {
		return fmt.Errorf("failed to write state file: %w", err)
	}

	return nil
}

// writeFileAtomic writes data to path atomically: it writes to a temp file in
// the same directory, fsyncs it, then renames it over the target. A crash, OOM,
// or power loss mid-write then leaves either the old file or the complete new
// one — never a truncated/corrupt file, which would fail decryption on the next
// read and feed the error-swallowing overwrite paths. The file is owner-only
// (0600), matching os.CreateTemp's default.
//
//declscope:shared // the envelope writer shares the store's atomic-write helper
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("failed to create temp state file: %w", err)
	}

	tmpName := tmp.Name()

	// Best-effort cleanup of the temp file if we bail out before renaming.
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()

		return fmt.Errorf("failed to write temp state file: %w", err)
	}

	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()

		return fmt.Errorf("failed to sync temp state file: %w", err)
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("failed to close temp state file: %w", err)
	}

	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("failed to rename temp state file: %w", err)
	}

	return nil
}

// fileExists reports whether a file exists at path.
func fileExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}

		return false, fmt.Errorf("failed to check state file: %w", err)
	}

	return true, nil
}

// isFileEncrypted reports whether the file at path is encrypted.
func isFileEncrypted(path string) (bool, error) {
	data, err := os.ReadFile(path) //nolint:gosec // path is internal, not user input
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}

		return false, fmt.Errorf("failed to read state file: %w", err)
	}

	return crypt.IsEncrypted(data), nil
}

// Exists checks if any backing state file exists.
func (s *Store) Exists() (bool, error) {
	if !s.isSplit() {
		return fileExists(s.stateFilePath)
	}

	for _, svc := range s.servicesFor("") {
		ok, err := fileExists(s.servicePath(svc))
		if err != nil {
			return false, err
		}

		if ok {
			return true, nil
		}
	}

	return false, nil
}

// IsEncrypted checks if any backing state file is encrypted.
func (s *Store) IsEncrypted() (bool, error) {
	if !s.isSplit() {
		return isFileEncrypted(s.stateFilePath)
	}

	for _, svc := range s.servicesFor("") {
		enc, err := isFileEncrypted(s.servicePath(svc))
		if err != nil {
			return false, err
		}

		if enc {
			return true, nil
		}
	}

	return false, nil
}

// Drain reads the state from file(s), optionally deleting the file(s).
// This implements StateDrainer for file-based storage.
// If service is empty, returns all services; otherwise filters to the specified service.
// If keep is false, the file(s) read is deleted after reading.
func (s *Store) Drain(_ context.Context, service staging.Service, keep bool) (*staging.State, error) {
	defer s.lock()()

	return s.drainLocked(service, keep)
}

// WriteState saves the state to file(s).
// This implements StateWriter for file-based storage.
// If service is empty, writes all supported services; otherwise writes only the specified service.
func (s *Store) WriteState(_ context.Context, service staging.Service, state *staging.State) error {
	defer s.lock()()

	return s.writeStateLocked(service, state)
}

// drainLocked is the lock-free core of Drain. It must be called with the store
// lock held (see Drain and Update).
func (s *Store) drainLocked(service staging.Service, keep bool) (*staging.State, error) {
	if !s.isSplit() {
		return s.drainSingle(service, keep)
	}

	if service != "" {
		return s.drainServiceFile(service, keep)
	}

	// Read all supported service files and merge into one whole state.
	merged := staging.NewEmptyState()

	for _, svc := range s.servicesFor("") {
		st, err := s.drainServiceFile(svc, keep)
		if err != nil {
			return nil, err
		}

		merged.Merge(st)
	}

	return merged, nil
}

// drainSingle reads the whole state from the single state file.
// Must be called with fileMu held.
func (s *Store) drainSingle(service staging.Service, keep bool) (*staging.State, error) {
	state, err := s.readFile(s.stateFilePath)
	if err != nil {
		return nil, err
	}

	if !keep {
		if err := os.Remove(s.stateFilePath); err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("failed to remove state file: %w", err)
		}
	}

	if service != "" {
		return state.ExtractService(service), nil
	}

	return state, nil
}

// drainServiceFile reads the state for a single service's file (split mode).
// Must be called with fileMu held.
func (s *Store) drainServiceFile(service staging.Service, keep bool) (*staging.State, error) {
	path := s.servicePath(service)

	state, err := s.readFile(path)
	if err != nil {
		return nil, err
	}

	if !keep {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("failed to remove state file: %w", err)
		}
	}

	return state.ExtractService(service), nil
}

// writeStateLocked is the lock-free core of WriteState. It must be called with
// the store lock held (see WriteState and Update).
func (s *Store) writeStateLocked(service staging.Service, state *staging.State) error {
	if !s.isSplit() {
		if service != "" {
			state = state.ExtractService(service)
		}

		return s.writeFile(s.stateFilePath, state)
	}

	if service != "" {
		return s.writeFile(s.servicePath(service), state.ExtractService(service))
	}

	for _, svc := range s.servicesFor("") {
		if err := s.writeFile(s.servicePath(svc), state.ExtractService(svc)); err != nil {
			return err
		}
	}

	return nil
}

// updateMidHook, when non-nil, is invoked inside Update while the store lock is
// held — after the fresh read and before the write-back. Tests use it to prove
// that no concurrent write can interleave within the atomic cycle. It is nil in
// production.
//
//nolint:gochecknoglobals // test hook for dependency injection
var updateMidHook func()

// Update performs an atomic read-modify-write of the working state under a
// single lock hold (see store.Updater). It re-reads the current state inside the
// lock, so a concurrent StageEntry from another process is serialized either
// fully before or fully after this cycle — never clobbered by a stale snapshot.
func (s *Store) Update(_ context.Context, service staging.Service, fn func(*staging.State) error) error {
	defer s.lock()()

	// A single file holds every service, and writing back one would drop the other.
	if !s.isSplit() {
		service = ""
	}

	state, err := s.drainLocked(service, true)
	if err != nil {
		return err
	}

	if updateMidHook != nil {
		updateMidHook()
	}

	if err := fn(state); err != nil {
		return err
	}

	return s.writeStateLocked(service, state)
}

// GetEntry retrieves the staged entry identified by key.
func (s *Store) GetEntry(_ context.Context, service staging.Service, key staging.EntryKey) (*staging.Entry, error) {
	defer s.lock()()

	state, err := s.readFile(s.pathFor(service))
	if err != nil {
		return nil, err
	}

	if entry, ok := state.Entries[service][key]; ok {
		return &entry, nil
	}

	return nil, staging.ErrNotStaged
}

// GetTag retrieves the staged tag changes identified by key.
func (s *Store) GetTag(_ context.Context, service staging.Service, key staging.EntryKey) (*staging.TagEntry, error) {
	defer s.lock()()

	state, err := s.readFile(s.pathFor(service))
	if err != nil {
		return nil, err
	}

	if tag, ok := state.Tags[service][key]; ok {
		return &tag, nil
	}

	return nil, staging.ErrNotStaged
}

// ListEntries returns all staged entries for a service.
// If service is empty, returns entries for all supported services.
// Empty service maps are omitted from the result.
func (s *Store) ListEntries(_ context.Context, service staging.Service) (map[staging.Service]map[staging.EntryKey]staging.Entry, error) {
	defer s.lock()()

	result := make(map[staging.Service]map[staging.EntryKey]staging.Entry)

	for _, svc := range s.servicesFor(service) {
		state, err := s.readFile(s.pathFor(svc))
		if err != nil {
			return nil, err
		}

		if len(state.Entries[svc]) > 0 {
			result[svc] = state.Entries[svc]
		}
	}

	return result, nil
}

// ListTags returns all staged tag changes for a service.
// If service is empty, returns tags for all supported services.
// Empty service maps are omitted from the result.
func (s *Store) ListTags(_ context.Context, service staging.Service) (map[staging.Service]map[staging.EntryKey]staging.TagEntry, error) {
	defer s.lock()()

	result := make(map[staging.Service]map[staging.EntryKey]staging.TagEntry)

	for _, svc := range s.servicesFor(service) {
		state, err := s.readFile(s.pathFor(svc))
		if err != nil {
			return nil, err
		}

		if len(state.Tags[svc]) > 0 {
			result[svc] = state.Tags[svc]
		}
	}

	return result, nil
}

// StageEntry adds or updates the staged entry identified by key. The stored
// Entry's Namespace is aligned to the key so it never drifts. App Configuration
// settings with the same name under different namespaces are distinct entries.
func (s *Store) StageEntry(_ context.Context, service staging.Service, key staging.EntryKey, entry staging.Entry) error {
	defer s.lock()()

	state, err := s.readFile(s.pathFor(service))
	if err != nil {
		return err
	}

	state.Entries[service][key] = entry

	return s.writeServiceState(service, state)
}

// StageTag adds or updates the staged tag changes identified by key.
func (s *Store) StageTag(_ context.Context, service staging.Service, key staging.EntryKey, tagEntry staging.TagEntry) error {
	defer s.lock()()

	state, err := s.readFile(s.pathFor(service))
	if err != nil {
		return err
	}

	state.Tags[service][key] = tagEntry

	return s.writeServiceState(service, state)
}

// UnstageEntry removes the staged entry identified by key.
func (s *Store) UnstageEntry(_ context.Context, service staging.Service, key staging.EntryKey) error {
	defer s.lock()()

	state, err := s.readFile(s.pathFor(service))
	if err != nil {
		return err
	}

	if _, ok := state.Entries[service][key]; !ok {
		return staging.ErrNotStaged
	}

	delete(state.Entries[service], key)

	return s.writeServiceState(service, state)
}

// UnstageTag removes the staged tag changes identified by key.
func (s *Store) UnstageTag(_ context.Context, service staging.Service, key staging.EntryKey) error {
	defer s.lock()()

	state, err := s.readFile(s.pathFor(service))
	if err != nil {
		return err
	}

	if _, ok := state.Tags[service][key]; !ok {
		return staging.ErrNotStaged
	}

	delete(state.Tags[service], key)

	return s.writeServiceState(service, state)
}

// ReplaceItem makes entry the only staged change of key, in one write.
func (s *Store) ReplaceItem(_ context.Context, service staging.Service, key staging.EntryKey, entry *staging.Entry) error {
	defer s.lock()()

	state, err := s.readFile(s.pathFor(service))
	if err != nil {
		return err
	}

	delete(state.Tags[service], key)

	if entry == nil {
		delete(state.Entries[service], key)
	} else {
		state.Entries[service][key] = *entry
	}

	return s.writeServiceState(service, state)
}

// UnstageAll removes all staged changes for a service.
// If service is empty, all supported services are cleared.
func (s *Store) UnstageAll(_ context.Context, service staging.Service) error {
	defer s.lock()()

	if !s.isSplit() {
		state, err := s.readFile(s.stateFilePath)
		if err != nil {
			return err
		}

		state.RemoveService(service)

		return s.writeFile(s.stateFilePath, state)
	}

	for _, svc := range s.servicesFor(service) {
		state, err := s.readFile(s.servicePath(svc))
		if err != nil {
			return err
		}

		state.RemoveService(svc)

		if err := s.writeFile(s.servicePath(svc), state.ExtractService(svc)); err != nil {
			return err
		}
	}

	return nil
}

// writeServiceState persists state to the file backing the given service.
// In split mode only that service's slice is written; in single-file mode the
// whole state is written.
func (s *Store) writeServiceState(service staging.Service, state *staging.State) error {
	if s.isSplit() {
		return s.writeFile(s.servicePath(service), state.ExtractService(service))
	}

	return s.writeFile(s.stateFilePath, state)
}

// initializeStateMaps ensures all nested maps are initialized.
func initializeStateMaps(state *staging.State) {
	if state.Entries == nil {
		state.Entries = make(map[staging.Service]map[staging.EntryKey]staging.Entry)
	}

	if state.Entries[staging.ServiceParam] == nil {
		state.Entries[staging.ServiceParam] = make(map[staging.EntryKey]staging.Entry)
	}

	if state.Entries[staging.ServiceSecret] == nil {
		state.Entries[staging.ServiceSecret] = make(map[staging.EntryKey]staging.Entry)
	}

	if state.Tags == nil {
		state.Tags = make(map[staging.Service]map[staging.EntryKey]staging.TagEntry)
	}

	if state.Tags[staging.ServiceParam] == nil {
		state.Tags[staging.ServiceParam] = make(map[staging.EntryKey]staging.TagEntry)
	}

	if state.Tags[staging.ServiceSecret] == nil {
		state.Tags[staging.ServiceSecret] = make(map[staging.EntryKey]staging.TagEntry)
	}
}

// Delete removes all backing state files without reading their contents.
// This is useful for discarding state when decryption is not needed.
func (s *Store) Delete() error {
	defer s.lock()()

	if !s.isSplit() {
		if err := os.Remove(s.stateFilePath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("failed to remove state file: %w", err)
		}

		return nil
	}

	for _, svc := range s.servicesFor("") {
		if err := os.Remove(s.servicePath(svc)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("failed to remove state file: %w", err)
		}
	}

	return nil
}

// Compile-time checks that Store implements the storage interfaces.
var (
	_ store.FileStore         = (*Store)(nil)
	_ store.ReadWriteOperator = (*Store)(nil)
	_ store.WorkingStore      = (*Store)(nil)
)
