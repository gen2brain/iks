//go:build !unix

package main

import "os"

func notifyShot(chan<- os.Signal) {}
