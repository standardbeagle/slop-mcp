package auth

import (
	"errors"
	"testing"

	"github.com/standardbeagle/slop-mcp/internal/filelock"
)

// A second store stands in for a second slop-mcp process. It acts as early as
// it can: after the first has loaded the token file and before it saves it.
func TestTokenStore_KeepsChangeOfOtherProcess(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	first, second := NewTokenStore(), NewTokenStore()
	for _, name := range []string{"leaving", "staying"} {
		if err := first.SetToken(&MCPToken{ServerName: name, AccessToken: "old"}); err != nil {
			t.Fatal(err)
		}
	}
	logout := func() {
		if err := second.DeleteToken("leaving"); err != nil {
			t.Error(err)
		}
	}

	unlock, err := first.Lock()
	if err != nil {
		t.Fatal(err)
	}
	// What a refresh does: read, renew, save, all under Lock.
	fresh, err := first.GetToken("staying")
	if err != nil {
		t.Fatal(err)
	}
	fresh.AccessToken = "new"
	if err := first.SetTokenLocked(fresh); err != nil {
		t.Fatal(err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}

	wait := false
	err = first.update(func(tf *TokenFile) {
		release, err := filelock.TryLock(first.Path())
		if err == nil {
			_ = release()
			// storeMu is held here; another process would not see it.
			storeMu.Unlock()
			logout()
			storeMu.Lock()
		} else if errors.Is(err, filelock.ErrLocked) {
			wait = true
		} else {
			t.Error(err)
		}
		tf.Tokens["joining"] = &MCPToken{ServerName: "joining"}
	})
	if err != nil {
		t.Fatal(err)
	}
	if wait {
		logout()
	}

	tf, err := first.Load()
	if err != nil {
		t.Fatal(err)
	}
	if tf.Tokens["leaving"] != nil {
		t.Error("the logout was undone")
	}
	if tf.Tokens["joining"] == nil {
		t.Error("the login was lost")
	}
	if got := tf.Tokens["staying"]; got == nil || got.AccessToken != "new" {
		t.Errorf("the refreshed token was lost: %v", got != nil)
	}
}
