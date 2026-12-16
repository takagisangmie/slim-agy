package app

import "syscall"

const (
	readTermios  = syscall.TCGETS
	writeTermios = syscall.TCSETS
)
