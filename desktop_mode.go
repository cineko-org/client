//go:build !server

package main

// serverRuntime is false in the desktop build, which the Launcher starts and
// which shows its UI in a Wails window.
const serverRuntime = false
