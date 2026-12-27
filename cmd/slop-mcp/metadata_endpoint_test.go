package main

import (
	"net/url"
	"testing"
)

// The command prints full metadata; without verbose the server sends a short list.
func TestMetadataEndpoint_AsksForFullMetadata(t *testing.T) {
	for _, name := range []string{"", "my mcp"} {
		u, err := url.Parse(metadataEndpoint(mcpMetadataOptions{port: 8080, mcpName: name}))
		if err != nil {
			t.Fatal(err)
		}
		if q := u.Query(); u.Path != "/metadata" || q.Get("verbose") != "true" || q.Get("mcp_name") != name {
			t.Errorf("name %q: endpoint %s", name, u)
		}
	}
}
