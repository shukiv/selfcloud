// SPDX-License-Identifier: AGPL-3.0-or-later

package fsutil

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
)

// lockPoll is how often Lock tries again while another holder has the lock.
const lockPoll = 10 * time.Millisecond

// TryLock takes an exclusive lock on f without waiting. It fails with an error that wraps syscall.EWOULDBLOCK when
// another open file holds the lock, in this process or another. The lock ends with Unlock or when f is closed.
func TryLock(f *os.File) error { return tryLock(f) }

// Lock takes an exclusive lock on f and waits for another holder to let go, until ctx ends. It returns ctx's error then.
func Lock(ctx context.Context, f *os.File) error {
	for {
		err := tryLock(f)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// Unlock releases a lock taken with TryLock or Lock.
func Unlock(f *os.File) error { return unlock(f) }
