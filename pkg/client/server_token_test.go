// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package client

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	log "github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testServerToken = "test-server-token"
	testClientToken = "test-client-token"
)

type testSession string

func (s testSession) Initialize()                                         {}
func (s testSession) Initialized() bool                                   { return true }
func (s testSession) NotificationChannel() chan<- mcp.JSONRPCNotification { return nil }
func (s testSession) SessionID() string                                   { return string(s) }

// fakeTFE records the Authorization header of every request that it receives.
type fakeTFE struct {
	*httptest.Server
	mu   sync.Mutex
	auth []string
}

func newFakeTFE(t *testing.T, start func(http.Handler) *httptest.Server) *fakeTFE {
	f := &fakeTFE{}
	f.Server = start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/vnd.api+json")
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	f.Config.ErrorLog = nil
	t.Cleanup(f.Close)
	return f
}

func (f *fakeTFE) received() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.auth...)
}

// clientInputs are the ways for a client to send a setting with its request.
var clientInputs = map[string]func(r *http.Request, key, value string){
	"header":           func(r *http.Request, key, value string) { r.Header.Set(key, value) },
	"lowercase header": func(r *http.Request, key, value string) { r.Header.Set(strings.ToLower(key), value) },
	"query": func(r *http.Request, key, value string) {
		q := r.URL.Query()
		q.Set(key, value)
		r.URL.RawQuery = q.Encode()
	},
}

// callTFE sends the request through the middleware, then lists organizations with the client of the session.
func callTFE(t *testing.T, r *http.Request, useSession func(http.ResponseWriter, *http.Request, server.ClientSession, *log.Logger)) {
	logger := log.New()
	logger.SetOutput(io.Discard)
	session := testSession(t.Name())
	t.Cleanup(func() {
		DeleteTfeClient(session.SessionID())
		DeleteHttpClient(session.SessionID())
	})

	handler := TerraformContextMiddleware(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		useSession(w, r, session, logger)
	}))
	handler.ServeHTTP(httptest.NewRecorder(), r)
}

func viaSessionRegistration(_ http.ResponseWriter, r *http.Request, session server.ClientSession, logger *log.Logger) {
	NewSessionHandler(r.Context(), session, logger)
	if c := GetTfeClient(session.SessionID()); c != nil {
		_, _ = c.Organizations.List(r.Context(), nil)
	}
}

func viaToolCall(_ http.ResponseWriter, r *http.Request, session server.ClientSession, logger *log.Logger) {
	ctx := (&server.MCPServer{}).WithContext(r.Context(), session)
	if c, err := GetTfeClientFromContext(ctx, logger); err == nil {
		_, _ = c.Organizations.List(ctx, nil)
	}
}

var clientCreators = map[string]func(http.ResponseWriter, *http.Request, server.ClientSession, *log.Logger){
	"session registration": viaSessionRegistration,
	"tool call":            viaToolCall,
}

func TestServerTokenIsOnlySentToServerAddress(t *testing.T) {
	for inputName, set := range clientInputs {
		for creatorName, create := range clientCreators {
			t.Run(inputName+"/"+creatorName, func(t *testing.T) {
				configured := newFakeTFE(t, httptest.NewServer)
				other := newFakeTFE(t, httptest.NewServer)
				t.Setenv(TerraformToken, testServerToken)
				t.Setenv(TerraformAddress, configured.URL)
				t.Setenv(TerraformSkipTLSVerify, "")

				r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
				set(r, TerraformAddress, other.URL)
				callTFE(t, r, create)

				assert.Empty(t, other.received())
				require.NotEmpty(t, configured.received())
				for _, auth := range configured.received() {
					assert.Equal(t, "Bearer "+testServerToken, auth)
				}
			})
		}
	}
}

func TestServerTokenKeepsServerTLSVerification(t *testing.T) {
	for inputName, set := range clientInputs {
		for creatorName, create := range clientCreators {
			t.Run(inputName+"/"+creatorName, func(t *testing.T) {
				// The certificate of this server is not trusted, so a verified connection never sends a request.
				configured := newFakeTFE(t, httptest.NewTLSServer)
				t.Setenv(TerraformToken, testServerToken)
				t.Setenv(TerraformAddress, configured.URL)
				t.Setenv(TerraformSkipTLSVerify, "")

				r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
				set(r, TerraformSkipTLSVerify, "true")
				callTFE(t, r, create)

				assert.Empty(t, configured.received())
			})
		}
	}
}

func TestServerTokenHonoursServerTLSSetting(t *testing.T) {
	configured := newFakeTFE(t, httptest.NewTLSServer)
	t.Setenv(TerraformToken, testServerToken)
	t.Setenv(TerraformAddress, configured.URL)
	t.Setenv(TerraformSkipTLSVerify, "true")

	callTFE(t, httptest.NewRequest(http.MethodPost, "/mcp", nil), viaSessionRegistration)

	assert.Contains(t, configured.received(), "Bearer "+testServerToken)
}

func TestServerTokenIgnoresClientAddressWithoutServerAddress(t *testing.T) {
	t.Setenv(TerraformToken, testServerToken)
	t.Setenv(TerraformAddress, "")
	t.Setenv(TerraformSkipTLSVerify, "")

	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.Header.Set(TerraformAddress, "https://client.invalid")
	r.Header.Set(TerraformSkipTLSVerify, "true")

	TerraformContextMiddleware(log.New())(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// An empty address makes CreateTfeClientForSession use DefaultTerraformAddress.
		assert.Equal(t, "", r.Context().Value(contextKey(TerraformAddress)))
		assert.False(t, parseTerraformSkipTLSVerify(r.Context()))
	})).ServeHTTP(httptest.NewRecorder(), r)
}

func TestClientTokenKeepsClientSettings(t *testing.T) {
	for _, inputName := range []string{"header", "lowercase header", "query"} {
		for creatorName, create := range clientCreators {
			t.Run(inputName+"/"+creatorName, func(t *testing.T) {
				configured := newFakeTFE(t, httptest.NewServer)
				own := newFakeTFE(t, httptest.NewTLSServer)
				t.Setenv(TerraformToken, testServerToken)
				t.Setenv(TerraformAddress, configured.URL)
				t.Setenv(TerraformSkipTLSVerify, "")

				r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
				r.Header.Set(TerraformToken, testClientToken)
				clientInputs[inputName](r, TerraformAddress, own.URL)
				clientInputs[inputName](r, TerraformSkipTLSVerify, "true")
				callTFE(t, r, create)

				assert.Empty(t, configured.received())
				require.NotEmpty(t, own.received())
				for _, auth := range own.received() {
					assert.Equal(t, "Bearer "+testClientToken, auth)
				}
			})
		}
	}
}
