package onvif

import (
	"math"

	"github.com/NNTin/emeet-onvif-bridge/internal/pixyd"
)

// ONVIF generic PTZ spaces the bridge supports.
const (
	SpacePanTiltPosition    = "http://www.onvif.org/ver10/tptz/PanTiltSpaces/PositionGenericSpace"
	SpaceZoomPosition       = "http://www.onvif.org/ver10/tptz/ZoomSpaces/PositionGenericSpace"
	SpacePanTiltTranslation = "http://www.onvif.org/ver10/tptz/PanTiltSpaces/TranslationGenericSpace"
	SpaceZoomTranslation    = "http://www.onvif.org/ver10/tptz/ZoomSpaces/TranslationGenericSpace"
	SpacePanTiltVelocity    = "http://www.onvif.org/ver10/tptz/PanTiltSpaces/VelocityGenericSpace"
	SpaceZoomVelocity       = "http://www.onvif.org/ver10/tptz/ZoomSpaces/VelocityGenericSpace"
	SpacePanTiltSpeed       = "http://www.onvif.org/ver10/tptz/PanTiltSpaces/GenericSpeedSpace"
	SpaceZoomSpeed          = "http://www.onvif.org/ver10/tptz/ZoomSpaces/ZoomGenericSpeedSpace"
)

// The generic spaces map linearly onto emeet-pixyd's absolute range:
//
//	pan  x in [-1, 1]      <-> -150..150 degrees
//	tilt y in [yMin, 1]    <->  -84..90 degrees (y = tilt / 90; below
//	                            pixyd.TiltSafeMin is never offered)
//	zoom z in [0, 1]       <->  100..150 percent
//
// Relative moves use the same scale for the step (x = 1 is 150 degrees of
// pan, y = 1 is 90 degrees of tilt, z = 1 is 50 percent of zoom) and are
// clamped to the limits. Positions are whole degrees and percent, so the
// generic values are rounded to the nearest one.
const (
	panScale  = float64(pixyd.PanMax)  // degrees per unit
	tiltScale = float64(pixyd.TiltMax) // degrees per unit
	zoomScale = float64(pixyd.ZoomMax - pixyd.ZoomMin)
)

// tiltYMin is the lowest generic tilt value, pixyd.TiltSafeMin / 90.
var tiltYMin = float64(pixyd.TiltSafeMin) / tiltScale

func clampF(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

func clampI(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// genericPosition is a position in the generic position spaces.
type genericPosition struct{ X, Y, Z float64 }

func toGeneric(p pixyd.Position) genericPosition {
	return genericPosition{
		X: float64(p.Pan) / panScale,
		Y: float64(p.Tilt) / tiltScale,
		Z: float64(p.Zoom-pixyd.ZoomMin) / zoomScale,
	}
}

func panFromGeneric(x float64) int {
	return clampI(int(math.Round(x*panScale)), pixyd.PanMin, pixyd.PanMax)
}

func tiltFromGeneric(y float64) int {
	return clampI(int(math.Round(y*tiltScale)), pixyd.TiltSafeMin, pixyd.TiltMax)
}

func zoomFromGeneric(z float64) int {
	return clampI(pixyd.ZoomMin+int(math.Round(z*zoomScale)), pixyd.ZoomMin, pixyd.ZoomMax)
}

// safePosition clamps a device position into the range the bridge may send.
func safePosition(p pixyd.Position) pixyd.Position {
	return pixyd.Position{
		Pan:  clampI(p.Pan, pixyd.PanMin, pixyd.PanMax),
		Tilt: clampI(p.Tilt, pixyd.TiltSafeMin, pixyd.TiltMax),
		Zoom: clampI(p.Zoom, pixyd.ZoomMin, pixyd.ZoomMax),
	}
}

// relativeTarget applies a generic translation to a device position.
func relativeTarget(from pixyd.Position, dx, dy, dz float64) pixyd.Position {
	return safePosition(pixyd.Position{
		Pan:  from.Pan + int(math.Round(dx*panScale)),
		Tilt: from.Tilt + int(math.Round(dy*tiltScale)),
		Zoom: from.Zoom + int(math.Round(dz*zoomScale)),
	})
}
