//go:build !windows

package main

import (
	"context"
	"errors"
)

func runAsService(func(context.Context) error) (bool, error) { return false, nil }

func install([]string) error {
	return errors.New("install is for Windows. On Linux use install-linux.sh from the release archive")
}

func uninstall() error {
	return errors.New("uninstall is for Windows")
}
