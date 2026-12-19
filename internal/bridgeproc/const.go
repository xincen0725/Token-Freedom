package bridgeproc

import (
	"path/filepath"
	"time"
)

const (
	// StartupTimeout is how long a started converter gets to open its port.
	StartupTimeout = 20 * time.Second
	// FailedRetrySecs is the backoff before retrying a bridge that failed to
	// come up (long enough not to churn, short enough to self-heal).
	FailedRetrySecs = 300.0
	// KeepaliveMinutes is the default keep-alive interval.
	KeepaliveMinutes = 12.0
	// TestIntervalSecs matches mihomo's own group test interval.
	TestIntervalSecs = 300
)

func filepathJoin(dir, name string) string {
	return filepath.Join(dir, name)
}
