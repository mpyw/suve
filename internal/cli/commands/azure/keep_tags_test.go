package azure_test

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"

	"github.com/mpyw/suve/internal/cli/commands/azure"
	azureprovider "github.com/mpyw/suve/internal/provider/azure"
)

// keepTagsVault is a fake Key Vault with the one secret "s", tagged owner=team-a.
type keepTagsVault struct {
	url        string
	unreadable bool     // the caller may neither read nor list
	written    []string // the bodies of the writes
}

func (v *keepTagsVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The SDK sends its first request without a token and expects a challenge.
	if r.Header.Get("Authorization") == "" {
		w.Header().Set("WWW-Authenticate", `Bearer authorization="https://login.microsoftonline.com/t", resource="https://vault.azure.net"`)
		w.WriteHeader(http.StatusUnauthorized)

		return
	}

	w.Header().Set("Content-Type", "application/json")

	secret := `{"id":"` + v.url + `/secrets/s/v1","value":"old","contentType":"text/plain","tags":{"owner":"team-a"},` +
		`"attributes":{"enabled":true,"created":1000,"updated":1000}}`

	switch {
	case r.Method == http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		v.written = append(v.written, string(body))
	case v.unreadable:
		w.WriteHeader(http.StatusForbidden)

		_, _ = io.WriteString(w, `{"error":{"code":"Forbidden","message":"no"}}`)

		return
	case strings.HasSuffix(r.URL.Path, "/versions"):
		_, _ = io.WriteString(w, `{"value":[`+secret+`]}`)

		return
	}

	_, _ = io.WriteString(w, secret)
}

// TestKeepTags guards #1142 through the real commands: each one that writes a new
// Key Vault version copies the tags, and --no-keep-tags reaches the store.
func TestKeepTags(t *testing.T) {
	const (
		kept    = `{"contentType":"text/plain","tags":{"owner":"team-a"},"value":"new"}`
		dropped = `{"value":"new"}`
	)

	for name, args := range map[string][]string{
		"secret update":      {"secret", "update", "--yes"},
		"stage secret apply": {"stage", "secret", "apply", "--yes", "--ignore-conflicts"},
		"stage apply":        {"stage", "apply", "--yes", "--ignore-conflicts"},
	} {
		t.Run(name, func(t *testing.T) {
			vault := &keepTagsVault{}
			server := httptest.NewTLSServer(vault)
			t.Cleanup(server.Close)

			vault.url = server.URL

			t.Setenv(azureprovider.KeyVaultEndpointEnvVar, server.URL)
			t.Setenv("AZURE_KEYVAULT_NAME", "vault")
			t.Setenv("AZURE_APPCONFIG_NAME", "")
			t.Setenv("SUVE_STAGING_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
			t.Setenv("HOME", t.TempDir())

			exec := func(args ...string) error {
				var out bytes.Buffer

				app := &cli.Command{Name: "suve", Writer: &out, ErrWriter: &out, Commands: []*cli.Command{azure.Command()}}
				err := app.Run(t.Context(), append([]string{"suve", "azure"}, args...))
				t.Log(out.String())

				return err
			}

			// run writes the value "new" with the command and extra flags.
			run := func(unreadable bool, flags ...string) error {
				vault.written = nil
				full := append(append([]string{}, args...), flags...)

				if args[0] == "secret" {
					full = append(full, "s", "new")
				} else {
					vault.unreadable = false

					require.NoError(t, exec("stage", "secret", "edit", "s", "new"))
				}

				vault.unreadable = unreadable

				return exec(full...)
			}

			require.NoError(t, run(false))
			require.Len(t, vault.written, 1)
			assert.JSONEq(t, kept, vault.written[0])

			require.NoError(t, run(false, "--no-keep-tags"))
			require.Len(t, vault.written, 1)
			assert.JSONEq(t, dropped, vault.written[0])

			require.Error(t, run(true))
			assert.Empty(t, vault.written)

			require.NoError(t, run(true, "--no-keep-tags"))
			require.Len(t, vault.written, 1)
			assert.JSONEq(t, dropped, vault.written[0])
		})
	}
}
