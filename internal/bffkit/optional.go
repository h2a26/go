package bffkit

// The generated API types use pointers for fields an answer may leave out.

// Opt is a field that is left out when v is empty or zero.
func Opt[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}
	return &v
}

// Val is the value of a field the app may have left out: empty or zero then.
func Val[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}
