package main

import (
	"embed"
	"io/fs"
	"log"

	"tg-x/internal/app"
)

//go:embed all:web/dist
var ui embed.FS

func main() {
	assets, err := fs.Sub(ui, "web/dist")
	if err != nil {
		log.Fatal(err)
	}
	app.Run(assets)
}
