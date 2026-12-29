package app_test

import (
	"testing"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
)

// The apps read a prompt with device.proto's message and trust-safety writes its own: both must
// stay the same on the wire.
func TestAppsReadThePrompt(t *testing.T) {
	ours := (&safetyv1.RideCheckPrompted{}).ProtoReflect().Descriptor().Fields()
	apps := (&devicev1.RideCheckPrompted{}).ProtoReflect().Descriptor().Fields()
	if ours.Len() != apps.Len() {
		t.Fatalf("%d fields, the apps know %d", ours.Len(), apps.Len())
	}
	for i := range ours.Len() {
		a, b := ours.Get(i), apps.Get(i)
		if a.Name() != b.Name() || a.Number() != b.Number() || a.Kind() != b.Kind() {
			t.Errorf("%s = %d (%s), the apps have %s = %d (%s)", a.Name(), a.Number(), a.Kind(), b.Name(), b.Number(), b.Kind())
		}
	}
}
