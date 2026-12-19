//go:build server

package main

// serverRuntime is true in the container build, which starts without a
// Launcher and serves its UI over HTTP.
const serverRuntime = true
