package main

import "embed"

//go:embed resources/x64/WinDivert64.sys resources/x86/WinDivert32.sys
var embeddedFiles embed.FS
