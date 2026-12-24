//go:build !linux && !darwin

package env

import "errors"

func swapNamesOnDisk(_, _ string) error {
	return errors.New("this system can't swap two names in one step")
}
