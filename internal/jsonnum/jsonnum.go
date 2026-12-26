// Package jsonnum decodes JSON without rounding large integers.
//
// encoding/json turns every number into a float64 when the target is an any,
// which changes integers beyond 2^53: lease tokens, snowflake IDs, nanosecond
// timestamps.
package jsonnum

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"reflect"
)

// maxExact is the magnitude from which on a float64 skips integers: it holds 2^53,
// but adding 1 to that gives 2^53 again.
const maxExact = 1 << 53

// Decode decodes one JSON value like json.Unmarshal into an any, except that an
// integer from 2^53 on that fits an int64 becomes an int64. Every other number
// stays a float64 on purpose: scripts divide them, and SLOP cuts off the
// fraction when it divides two integers.
func Decode(data []byte) (any, error) {
	var v any
	if err := Unmarshal(data, &v); err != nil {
		return nil, err
	}
	return Convert(v)
}

// Unmarshal is json.Unmarshal, except that a number decoded into an any stays a
// json.Number. Marshalling it writes the same digits again, so a file that is
// read, changed in one place and written keeps every other number as it was.
// Convert such a value before a script sees it.
func Unmarshal(data []byte, target any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(target); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the JSON value")
	}
	return nil
}

// Convert turns the json.Number values in v, which Unmarshal decoded, into what
// Decode gives. It changes the maps and lists in v.
func Convert(v any) (any, error) {
	var err error
	switch val := v.(type) {
	case map[string]any:
		for k, e := range val {
			if val[k], err = Convert(e); err != nil {
				return nil, err
			}
		}
	case []any:
		for i, e := range val {
			if val[i], err = Convert(e); err != nil {
				return nil, err
			}
		}
	case json.Number:
		if i, err := val.Int64(); err == nil && (i >= maxExact || i <= -maxExact) {
			return i, nil
		}
		return val.Float64()
	}
	return v, nil
}

// Restore returns the value one of texts holds when that is rounded, a value
// decoded with float64 numbers, before its rounding. Otherwise it returns
// rounded itself. MCP servers send structured content a second time as text, and
// the SDK has rounded the structured one by the time we see it.
func Restore(rounded any, texts ...string) any {
	if !mayBeRounded(rounded) {
		return rounded
	}
	for _, text := range texts {
		var same any
		if json.Unmarshal([]byte(text), &same) != nil || !reflect.DeepEqual(same, rounded) {
			continue
		}
		if exact, err := Decode([]byte(text)); err == nil {
			return exact
		}
	}
	return rounded
}

// mayBeRounded reports whether v holds a number from 2^53 on: 2^53+1 is rounded
// down to 2^53.
func mayBeRounded(v any) bool {
	switch val := v.(type) {
	case map[string]any:
		for _, e := range val {
			if mayBeRounded(e) {
				return true
			}
		}
	case []any:
		for _, e := range val {
			if mayBeRounded(e) {
				return true
			}
		}
	case float64:
		return math.Abs(val) >= maxExact
	}
	return false
}
