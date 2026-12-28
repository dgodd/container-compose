package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// exitInterrupted is the conventional exit status after SIGINT.
const exitInterrupted = 130

var errInterrupted = errors.New("interrupted")

var (
	interruptCh   = make(chan struct{})
	interruptOnce sync.Once
)

// interrupted reports whether SIGINT/SIGTERM has been received. Commands check
// it between steps so Ctrl-C stops a multi-service operation cleanly instead
// of killing this process mid-step. It is a variable so tests can stub it.
var interrupted = func() bool {
	select {
	case <-interruptCh:
		return true
	default:
		return false
	}
}

func markInterrupted() {
	interruptOnce.Do(func() { close(interruptCh) })
}

// handleSignals keeps SIGINT/SIGTERM from killing this process outright.
//
// Ctrl-C in a terminal already reaches the `container` child processes (they
// share the foreground process group), so the first signal only marks the run
// as interrupted; SIGTERM, which is usually sent to this process alone, is also
// forwarded to running children. A second signal exits immediately.
func handleSignals() (stop func()) {
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		count := 0
		for {
			select {
			case <-done:
				return
			case sig := <-sigs:
				count++
				if count > 1 {
					fmt.Fprintln(os.Stderr, "Forced exit")
					os.Exit(exitInterrupted)
				}
				markInterrupted()
				if sig == syscall.SIGTERM {
					signalChildren(sig)
				}
				log.Println("Interrupted; finishing the current step (press Ctrl-C again to force exit)")
			}
		}
	}()
	return func() {
		signal.Stop(sigs)
		close(done)
	}
}
