package main

import (
	"embed"
	"io/fs"
)

//go:embed static/*
var embeddedStatic embed.FS

// Router.Static strips the URL prefix before opening the embedded file.
var staticFiles = func() fs.FS {
	files, err := fs.Sub(embeddedStatic, "static")
	if err != nil {
		panic(err)
	}
	return files
}()
