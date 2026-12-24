//go:build !linux && !(windows && (amd64 || 386))

package mambo

import "time"

func openLink(Options) (link, error) { return nil, ErrUnsupported }

func clock() func() time.Duration {
	started := time.Now()
	return func() time.Duration { return time.Since(started) }
}
