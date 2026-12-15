// Package carpics lists the car picture keys the apps bundle and the CDN serves
// (ADR-0020): design/cars/models.json is the source, and a test keeps this list equal to
// it. A key names cars/v<Version>/<key>/<view>-<colour>.png.
package carpics

import "slices"

// Version is models.json's version; it is part of every picture URL.
const Version = 1

// Keys are the models with pictures, then the body fallbacks.
var Keys = []string{
	"perodua-bezza", "perodua-myvi", "proton-saga",
	"perodua-alza", "toyota-veloz", "mitsubishi-xpander",
	"honda-civic", "toyota-corolla", "mazda-3",
	"generic-sedan", "generic-hatch", "generic-mpv", "generic-suv",
}

// Colours are the colours every picture is drawn in, in the order the driver's picker
// shows them (models.json "colours"); a test keeps the two equal. A driver may also pick
// "other", which has no picture.
var Colours = []string{"white", "silver", "grey", "black", "red", "blue", "brown", "green"}

// Known reports whether key has pictures.
func Known(key string) bool { return slices.Contains(Keys, key) }

// For is a catalog model's picture key: its own when it has pictures, else its body's
// fallback, else none (SVC-FR-08).
func For(modelID string, hasPicture bool, body string) string {
	if hasPicture && Known(modelID) {
		return modelID
	}
	switch body {
	case "SEDAN", "HATCH", "MPV", "SUV":
		return "generic-" + map[string]string{"SEDAN": "sedan", "HATCH": "hatch", "MPV": "mpv", "SUV": "suv"}[body]
	}
	return ""
}
