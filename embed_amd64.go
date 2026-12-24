package main

import "embed"

//go:embed resources/x64/WinDivert64.sys
var embeddedFiles embed.FS
