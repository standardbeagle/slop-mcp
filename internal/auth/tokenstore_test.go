package auth

import (
	"path/filepath"
	"testing"
	"time"
)

func TestNewTokenStoreHonorsXDGConfigHome(t *testing.T) {
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("HOME", filepath.Join(t.TempDir(), "home"))

	store := NewTokenStore()

	want := filepath.Join(configHome, "slop-mcp", "auth.json")
	if store.Path() != want {
		t.Fatalf("NewTokenStore path = %q, want %q", store.Path(), want)
	}
}

func TestNewTokenStoreFallsBackToHomeConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", home)

	store := NewTokenStore()

	want := filepath.Join(home, ".config", "slop-mcp", "auth.json")
	if store.Path() != want {
		t.Fatalf("NewTokenStore path = %q, want %q", store.Path(), want)
	}
}

func TestNewTokenStorePathUnavailable(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", "")

	store := NewTokenStore()

	if store.Path() != "" {
		t.Fatalf("NewTokenStore path = %q, want empty", store.Path())
	}
}

// A token that lives five minutes must be usable for most of them. With a fixed
// margin of five minutes it was refreshed on every request, and not sent at all
// when it could not be refreshed.
func TestIsExpired_MarginFollowsTheLifetime(t *testing.T) {
	tests := []struct {
		name           string
		lifetime, left time.Duration
		want           bool
	}{
		{"five-minute token, new", 5 * time.Minute, 5 * time.Minute, false},
		{"five-minute token, one minute left", 5 * time.Minute, time.Minute, false},
		{"five-minute token, 20 seconds left", 5 * time.Minute, 20 * time.Second, true},
		{"one-hour token, 6 minutes left", time.Hour, 6 * time.Minute, false},
		{"one-hour token, 4 minutes left", time.Hour, 4 * time.Minute, true},
		{"over", time.Hour, -time.Second, true},
		{"never valid", -time.Second, -time.Second, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expires := time.Now().Add(tt.left)
			token := &MCPToken{IssuedAt: expires.Add(-tt.lifetime), ExpiresAt: expires}
			if got := token.IsExpired(); got != tt.want {
				t.Errorf("IsExpired() = %v, want %v", got, tt.want)
			}
		})
	}
}
