package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidate(t *testing.T) {
	for _, tt := range []struct {
		timeout, interval string
		want              []string // in the error; none: valid
	}{
		{"", "", nil},
		{"30s", "1m30s", nil},
		{"", "0", nil},
		{"30", "", []string{`invalid timeout "30"`, "unit"}},
		{"soon", "", []string{`invalid timeout "soon"`}},
		{"0s", "", []string{`invalid timeout "0s"`, "more than zero"}},
		{"", "bad", []string{`invalid health_check_interval "bad"`}},
		{"", "-1s", []string{`invalid health_check_interval "-1s"`, "more than zero"}},
	} {
		err := MCPConfig{Name: "srv", Source: SourceProject, Timeout: tt.timeout, HealthCheckInterval: tt.interval}.Validate()
		if tt.want == nil {
			assert.NoError(t, err, "%q %q", tt.timeout, tt.interval)
			continue
		}
		require.Error(t, err, "%q %q", tt.timeout, tt.interval)
		for _, part := range append(tt.want, `mcp "srv" in .slop-mcp.kdl`) {
			assert.Contains(t, err.Error(), part)
		}
	}
}
