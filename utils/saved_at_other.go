//go:build !linux && !darwin

package utils

import (
	"os"
	"time"
)

func savedAt(info os.FileInfo) time.Time { return info.ModTime() }
