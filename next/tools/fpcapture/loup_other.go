//go:build !linux

package main

import "errors"

func loUp() error { return errors.New("lo-up is Linux only") }
