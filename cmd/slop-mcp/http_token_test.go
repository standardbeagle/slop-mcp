package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetFromServer_SendsTheConfiguredToken(t *testing.T) {
	var got string
	ts := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
	}))
	defer ts.Close()

	for token, want := range map[string]string{"": "", " tok-1 ": "Bearer tok-1"} {
		t.Setenv(httpTokenEnv, token)
		resp, err := getFromServer(ts.URL, 5*time.Second)
		require.NoError(t, err)
		resp.Body.Close()
		assert.Equal(t, want, got)
	}
}

func TestServerErrorText_SaysHowToAuthenticate(t *testing.T) {
	assert.Contains(t, serverErrorText(http.StatusUnauthorized, []byte("unauthorized\n")), "SLOP_MCP_HTTP_TOKEN")
	assert.Equal(t, "boom", serverErrorText(http.StatusInternalServerError, []byte("boom\n")))
}
