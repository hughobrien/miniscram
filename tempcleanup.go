package main

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
)

var (
	tempMu      sync.Mutex
	activeTemps = map[string]struct{}{}
)

func trackTemp(path string) {
	if path == "" {
		return
	}
	tempMu.Lock()
	activeTemps[path] = struct{}{}
	tempMu.Unlock()
}

func untrackTemp(path string) {
	if path == "" {
		return
	}
	tempMu.Lock()
	delete(activeTemps, path)
	tempMu.Unlock()
}

func trackedTempCount() int {
	tempMu.Lock()
	n := len(activeTemps)
	tempMu.Unlock()
	return n
}

func cleanupTrackedTemps() {
	tempMu.Lock()
	paths := make([]string, 0, len(activeTemps))
	for p := range activeTemps {
		paths = append(paths, p)
	}
	clear(activeTemps)
	tempMu.Unlock()
	for _, p := range paths {
		_ = os.Remove(p)
	}
}

func signalExitCode(sig os.Signal) int {
	switch sig {
	case os.Interrupt:
		return 130
	case syscall.SIGTERM:
		return 143
	default:
		return 1
	}
}

func handleSignal(sig os.Signal, exitFn func(int)) {
	cleanupTrackedTemps()
	exitFn(signalExitCode(sig))
}

func installSignalCleanup() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	go func() {
		sig, ok := <-ch
		if !ok {
			return
		}
		handleSignal(sig, os.Exit)
	}()
}
