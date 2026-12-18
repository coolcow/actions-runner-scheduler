//go:build !windows

package main

import "errors"

// Only a Windows node has an icon in the notification area (tray_windows.go).

var errNoTray = errors.New("an icon in the notification area exists only on Windows")

func startTray(string, func()) (trayIcon, error) { return nil, errNoTray }

func ownConsole() bool { return false }

func hasConsole() bool { return true }

func detach([]string) error { return errNoTray }

func showMessage(string, string, bool) {}
