//go:build !windows

package main

import (
	"errors"

	"github.com/coolcow/arsch/internal/runtime"
)

// osInstall outside Windows: a Linux node runs in Docker (docs/deployment.md).
type osInstall struct{}

var errInstallWindowsOnly = errors.New("install and uninstall are for Windows nodes; a Linux node runs in Docker (docs/deployment.md)")

func (osInstall) executable() (string, error)            { return "", errInstallWindowsOnly }
func (osInstall) startupDir() (string, error)            { return "", errInstallWindowsOnly }
func (osInstall) userEnv(string) string                  { return "" }
func (osInstall) setUserEnv(string, string) error        { return errInstallWindowsOnly }
func (osInstall) deleteUserEnv(string) error             { return errInstallWindowsOnly }
func (osInstall) registerApp(appEntry) error             { return errInstallWindowsOnly }
func (osInstall) unregisterApp() error                   { return errInstallWindowsOnly }
func (osInstall) start(string) error                     { return errInstallWindowsOnly }
func (osInstall) alive(runtime.ProcID) bool              { return false }
func (osInstall) runners(string) (int, error)            { return 0, errInstallWindowsOnly }
func (osInstall) removeAfterExit(string, []string) error { return errInstallWindowsOnly }
func (osInstall) spawn(string, []string, string) error   { return errInstallWindowsOnly }

func (osInstall) noEcho() func() { return func() {} }
