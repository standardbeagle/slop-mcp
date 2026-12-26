package jsonnum

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecode_KeepsLargeIntegersAndNothingElseChanges(t *testing.T) {
	for text, want := range map[string]any{
		`9007199254740993`:     int64(9007199254740993),
		`-9007199254740993`:    int64(-9007199254740993),
		`9223372036854775807`:  int64(9223372036854775807),
		`9007199254740992`:     int64(1 << 53),
		`-9007199254740992`:    int64(-1 << 53),
		`9007199254740991`:     float64(1<<53 - 1),
		`3`:                    float64(3),
		`2.5`:                  2.5,
		`1e20`:                 1e20,
		`18446744073709551615`: float64(18446744073709551615),
		`"9007199254740993"`:   "9007199254740993",
		`null`:                 nil,
		`{"a":[1,{"id":1234567890123456789}]}`: map[string]any{
			"a": []any{float64(1), map[string]any{"id": int64(1234567890123456789)}},
		},
	} {
		got, err := Decode([]byte(text))
		require.NoError(t, err, text)
		require.Equal(t, want, got, text)
	}
}

func TestDecode_RefusesWhatUnmarshalRefuses(t *testing.T) {
	for _, text := range []string{``, `{`, `hello`, `1 2`, `{} x`, `1e999`, `[1e999]`} {
		var v any
		require.Error(t, json.Unmarshal([]byte(text), &v), text)
		_, err := Decode([]byte(text))
		require.Error(t, err, text)
	}
}

func TestRestore(t *testing.T) {
	const exact = `{"id":9007199254740993}`
	var rounded any
	require.NoError(t, json.Unmarshal([]byte(exact), &rounded))

	want := map[string]any{"id": int64(9007199254740993)}
	require.Equal(t, want, Restore(rounded, "a summary", exact))
	require.Equal(t, rounded, Restore(rounded, `{"id":1234567890123456789}`), "a text that says something else")
	require.Equal(t, rounded, Restore(rounded))
}
