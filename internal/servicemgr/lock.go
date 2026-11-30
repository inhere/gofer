package servicemgr

import (
	"errors"
	"fmt"
	"sync"

	"github.com/inhere/gofer/internal/dblock"
)

var ErrLockBusy = errors.New("service instance is busy")

// Lock holds an OS file lock for an entire lifecycle operation. The lock file
// is intentionally retained after release: removing it could let a contender
// create a different inode while another process still holds the old one.
type Lock struct {
	l    *dblock.Lock
	once sync.Once
	err  error
}

func AcquireLock(path string) (*Lock, error) {
	l, err := dblock.TryAcquirePath(path)
	if err != nil {
		if errors.Is(err, dblock.ErrLocked) {
			return nil, fmt.Errorf("%w: %s", ErrLockBusy, path)
		}
		return nil, fmt.Errorf("lock service instance %s: %w", path, err)
	}
	return &Lock{l: l}, nil
}

func (l *Lock) Release() error {
	if l == nil {
		return nil
	}
	l.once.Do(func() {
		l.err = l.l.Release()
	})
	return l.err
}
