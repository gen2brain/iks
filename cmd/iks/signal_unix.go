//go:build unix

package main

import (
	"os"
	"os/signal"
	"syscall"
)

func notifyShot(c chan<- os.Signal) {
	signal.Notify(c, syscall.SIGUSR1)
}
