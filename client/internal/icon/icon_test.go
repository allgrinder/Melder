package icon

import (
	"image/color"
	"testing"
)

func TestRender(t *testing.T) {
	img := Render(32, Green)
	if c := img.NRGBAAt(0, 0); c.A != 0 {
		t.Fatalf("Ecke muss transparent sein: %v", c)
	}
	if c := img.NRGBAAt(16, 12); c.R != 255 || c.G != 255 || c.A != 255 {
		t.Fatalf("Ausrufezeichen muss weiß sein: %v", c)
	}
	want := color.NRGBA{Green.R, Green.G, Green.B, 255}
	if c := img.NRGBAAt(8, 16); c != want {
		t.Fatalf("Fläche muss grün sein: %v", c)
	}
}
