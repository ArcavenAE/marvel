//go:build !darwin

package bootid

import "errors"

func sysctl(string) (string, error) { return "", errors.New("no sysctl on this OS") }
