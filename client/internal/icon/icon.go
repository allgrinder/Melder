// Package icon zeichnet das Melder-Symbol (Kreis mit Ausrufezeichen) in
// beliebiger Größe und Farbe – für Tray-Icon, Toasts und das EXE-Symbol.
package icon

import (
	"image"
	"image/color"
	"math"
)

// Farben für die Verbindungszustände.
var (
	Green = color.RGBA{0x16, 0xa3, 0x4a, 0xff} // verbunden
	Amber = color.RGBA{0xd9, 0x77, 0x06, 0xff} // verbinde …
	Gray  = color.RGBA{0x6b, 0x72, 0x80, 0xff} // getrennt
	Red   = color.RGBA{0xdc, 0x26, 0x26, 0xff} // Token gesperrt / Fehler
	Blue  = color.RGBA{0x25, 0x63, 0xeb, 0xff} // App-Symbol
)

// Render zeichnet das Symbol mit 4×4-Supersampling (weiche Kanten).
// Die Pixel haben nicht vormultipliziertes Alpha (wie im ICO-Format).
func Render(size int, bg color.RGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	s := float64(size)
	const ss = 4
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var disc, mark float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					px := (float64(x) + (float64(sx)+0.5)/ss) / s
					py := (float64(y) + (float64(sy)+0.5)/ss) / s
					if math.Hypot(px-0.5, py-0.5) <= 0.47 {
						disc++
						if inMark(px, py) {
							mark++
						}
					}
				}
			}
			n := float64(ss * ss)
			if disc == 0 {
				continue
			}
			// Mischung aus Hintergrundfarbe und Weiß, Deckkraft = Kreisanteil.
			f := mark / disc
			c := color.NRGBA{
				R: uint8(float64(bg.R)*(1-f) + 255*f),
				G: uint8(float64(bg.G)*(1-f) + 255*f),
				B: uint8(float64(bg.B)*(1-f) + 255*f),
				A: uint8(255 * disc / n),
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

// inMark: Ausrufezeichen aus abgerundetem Balken und Punkt.
func inMark(x, y float64) bool {
	const w = 0.075 // halbe Breite
	if y >= 0.20 && y <= 0.58 && math.Abs(x-0.5) <= w {
		return true
	}
	if math.Hypot(x-0.5, y-0.20) <= w || math.Hypot(x-0.5, y-0.58) <= w {
		return true
	}
	return math.Hypot(x-0.5, y-0.76) <= 0.085
}
