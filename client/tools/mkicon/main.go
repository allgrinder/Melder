// mkicon schreibt das Melder-Symbol als PNG (für das EXE-Symbol beim Build).
//
//	go run ./tools/mkicon -o winres/icon.png
package main

import (
	"flag"
	"image/png"
	"log"
	"os"

	"github.com/allgrinder/melder/client/internal/icon"
)

func main() {
	out := flag.String("o", "icon.png", "Ausgabedatei")
	size := flag.Int("size", 256, "Kantenlänge in Pixeln")
	flag.Parse()
	f, err := os.Create(*out)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, icon.Render(*size, icon.Blue)); err != nil {
		log.Fatal(err)
	}
}
