package app

import "syscall"

const (
	readTermios  = syscall.TIOCGETA
	writeTermios = syscall.TIOCSETA
)
