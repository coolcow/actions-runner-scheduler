package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/coolcow/arsch/internal/config"
)

// logFileName is the log of a Windows node that runs without a console window, in its directory.
const logFileName = "arsch.log"

// maxLogFile is the size of the log file before it becomes arsch.log.1: two files at most.
const maxLogFile = 5 << 20

// runWindowsNode runs a Windows node (docs/windows.md "Status page and icon"). Started with a
// console window of its own (from Explorer, its Startup file or an update) or with -tray, it starts
// itself again without one, then runs with an icon in the notification area, its log in a file;
// started from a terminal, it logs there. It returns the exit code.
func runWindowsNode(path, root string, trayFlag bool) int {
	tray := trayFlag || ownConsole()
	if tray && hasConsole() {
		if other := nodeRunning(osInstall{}, config.StateDir); other != "" {
			showMessage("Actions Runner Scheduler", "The node runs already: its icon is in the notification area "+
				"(perhaps behind the arrow beside the clock).", false)
			return 0
		}
		args := os.Args[1:]
		if !trayFlag {
			args = append([]string{"-tray"}, args...)
		}
		if err := detach(args); err != nil {
			fmt.Fprintln(os.Stderr, "start without a window:", err)
			return 1
		}
		return 0
	}
	nodeTail = newLogTail(300)
	var file io.Writer
	logPath := filepath.Join(config.StateDir, logFileName)
	if tray {
		if err := os.MkdirAll(config.StateDir, 0o755); err != nil {
			showMessage("Actions Runner Scheduler", err.Error(), true)
			return 1
		}
		f, err := openRotatingFile(logPath, maxLogFile)
		if err != nil {
			showMessage("Actions Runner Scheduler", "The node cannot write its log: "+err.Error(), true)
			return 1
		}
		defer f.Close()
		file = f
	}
	log := slog.New(slog.NewTextHandler(nodeLog(os.Stdout, file, nodeTail), nil))
	if tray {
		ctx, quit := context.WithCancel(context.Background())
		defer quit()
		nodeBase = ctx
		t, err := startTray(logPath, func() {
			log.Info("quit from the icon in the notification area")
			quit()
		})
		if err != nil {
			log.Warn("no icon in the notification area; quit the node with the Task Manager", "error", err)
		} else {
			nodeTray = t
			defer t.close()
		}
	}
	err := run(path, root, false, log)
	if err == nil || errors.Is(err, context.Canceled) {
		return 0
	}
	log.Error("manager stopped", "error", err)
	if tray {
		showMessage("Actions Runner Scheduler stopped", err.Error()+"\n\nLog: "+logPath, true)
	}
	return 1
}
