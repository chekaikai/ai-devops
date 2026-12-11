package integrations

import (
	"time"

	"github.com/pcxx/ops-platform/internal/clock"
)

func nowMS() int64      { return time.Now().UnixMilli() }
func nowString() string { return clock.Now() }
