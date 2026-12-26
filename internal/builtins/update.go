package builtins

import (
	"fmt"
	"reflect"

	"github.com/standardbeagle/slop/pkg/slop"
)

// maxUpdateAttempts ends an update whose value others keep changing. Each lost
// attempt means that another script's change went through.
const maxUpdateAttempts = 100

// updateValue changes a stored value in one step: load it, compute the new one
// with a script's function, and store that only if the stored value is still the
// one the function was given. Otherwise it starts over.
//
// No lock is held while the function runs, so it may take long, call an MCP or
// use the stores itself. The price is that it can run more than once.
func updateValue[T any](load func() (T, slop.Value, error), compute func(slop.Value) (slop.Value, error), store func(seen T, value slop.Value) (bool, error)) (slop.Value, error) {
	for range maxUpdateAttempts {
		seen, current, err := load()
		if err != nil {
			return nil, err
		}
		value, err := compute(current)
		if err != nil {
			return nil, err
		}
		// What is stored is data: a set, for example, becomes its text. Return that
		// too, not what the function gave.
		value = copyValue(value)
		stored, err := store(seen, value)
		if err != nil {
			return nil, err
		}
		if stored {
			return value, nil
		}
	}
	return nil, fmt.Errorf("the value was changed by others during each of %d attempts; nothing was stored", maxUpdateAttempts)
}

// functionCaller returns what calls a function of the script that rt runs. SLOP
// has no call for that and does not export the type of its builtins, so this goes
// through the builtin map. Take it when registering: a script can give the name
// another meaning later.
func functionCaller(rt *slop.Runtime) func(fn, arg slop.Value) (slop.Value, error) {
	var callMap slop.BuiltinFunction
	if builtin, ok := rt.Context().Globals.Get("map"); ok {
		if v := reflect.Indirect(reflect.ValueOf(builtin)); v.Kind() == reflect.Struct {
			if f := v.FieldByName("Fn"); f.IsValid() {
				callMap, _ = f.Interface().(slop.BuiltinFunction)
			}
		}
	}
	return func(fn, arg slop.Value) (slop.Value, error) {
		if callMap == nil {
			return nil, fmt.Errorf("this version of SLOP gives no way to call a function")
		}
		results, err := callMap([]slop.Value{slop.NewListValue([]slop.Value{arg}), fn}, nil)
		if err != nil {
			return nil, err
		}
		list, ok := results.(*slop.ListValue)
		if !ok || len(list.Elements) != 1 {
			return nil, fmt.Errorf("the function gave no single result")
		}
		if failed, isErr := list.Elements[0].(*slop.ErrorValue); isErr {
			return nil, fmt.Errorf("cannot store an error value: %s", failed.Message)
		}
		return list.Elements[0], nil
	}
}

// requireFunction refuses what cannot be called, before anything is loaded.
func requireFunction(v slop.Value) error {
	switch v.Type() {
	case "function", "lambda", "builtin":
		return nil
	}
	return fmt.Errorf("needs a function such as (x) -> x + 1, got %s", v.Type())
}
