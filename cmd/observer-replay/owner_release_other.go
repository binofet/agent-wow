//go:build !linux

package main

import "errors"

func serveOwnerRelease(*observationInput) error {
	return errors.New("owner release requires Linux")
}
