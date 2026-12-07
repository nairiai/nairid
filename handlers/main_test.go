package handlers

import (
	"testing"
	"time"

	"nairid/internal/testsupport"
)

// productionTurnEndPause is turnEndPause as nairid has it, before TestMain shortens it.
var productionTurnEndPause = turnEndPause

func TestMain(m *testing.M) {
	turnEndPause = time.Millisecond
	testsupport.Main(m)
}
