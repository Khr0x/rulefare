// Package genericprobe is a fixture for the architecture tests: its
// instantiated generic types expose float64 only through their type
// arguments, never through fields or underlying types.
package genericprobe

// Marker is an empty generic type used by TestFloatGuardDetectsGenericTypeArguments.
type Marker[T any] struct{}

// RateMarker returns a Marker instantiated with float64.
func RateMarker() Marker[float64] { return Marker[float64]{} }

// IntMarker returns a Marker instantiated with int64.
func IntMarker() Marker[int64] { return Marker[int64]{} }
