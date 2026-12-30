package controller

import (
	"time"

	"github.com/behinddwalls/scm/server/core/reflog"
)

// What the tests of this package need to reach a limit.
const (
	MaxStack    = maxStack
	MaxSearched = maxSearched
	RecoverPage = recoverPage
)

// SetMaxMoveTime changes how long one request may keep others from moving a ref.
func (c *Controllers) SetMaxMoveTime(d time.Duration) { c.shared.turns = reflog.NewTurns(d) }
