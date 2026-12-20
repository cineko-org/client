//go:build (!darwin || !cgo) && !server

package main

func configureDesktopActivationPolicy(bool) bool { return true }

func removeDesktopActivationHandler() {}
