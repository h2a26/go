package params

import (
	"fmt"
	"reflect"
)

// NonNegative refuses a negative number or duration anywhere in v (struct fields, maps,
// slices): no FSD parameter is negative, and a sign slip is the commonest bad proposal.
// Services add their own rules on top.
func NonNegative(v any) error { return nonNegative(reflect.ValueOf(v), "") }

func nonNegative(v reflect.Value, path string) error {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return nil
		}
		return nonNegative(v.Elem(), path)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if v.Int() < 0 {
			return fmt.Errorf("%s must not be negative", name(path))
		}
	case reflect.Float32, reflect.Float64:
		if v.Float() < 0 || v.Float() != v.Float() {
			return fmt.Errorf("%s must not be negative", name(path))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() {
				if err := nonNegative(v.Field(i), path+"."+f.Name); err != nil {
					return err
				}
			}
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			if err := nonNegative(it.Value(), fmt.Sprintf("%s[%v]", path, it.Key())); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if err := nonNegative(v.Index(i), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func name(path string) string {
	if path == "" {
		return "value"
	}
	return path[1:]
}

// Validator runs NonNegative, then the service's own rules.
func Validator[T any](rules func(T) error) func(T) error {
	return func(v T) error {
		if err := NonNegative(v); err != nil {
			return err
		}
		if rules != nil {
			return rules(v)
		}
		return nil
	}
}
