//go:build !windows

package main

import "errors"

func protect(b []byte) ([]byte, error)   { return b, nil }
func unprotect(b []byte) ([]byte, error) { return b, nil }
func setKeepAwake(bool)                  {}
func canUpdate() bool                    { return false }
func installAndRestart(string) error     { return errors.New("Nur unter Windows möglich.") }
