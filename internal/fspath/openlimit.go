package fspath

import (
	"context"
	"os"
	"sync"
	"time"
)

// OpenLimit bounds optional FileInfo checks started by one caller so a stalled
// mount cannot leave unbounded opens behind. Each check gets one slot until its
// filesystem call returns, and callers give up when ctx ends.
type OpenLimit struct{ slots chan struct{} }

func NewOpenLimit(n int) *OpenLimit { return &OpenLimit{slots: make(chan struct{}, n)} }

func (l *OpenLimit) StatOpenContext(ctx context.Context, name string) (os.FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if l != nil && l.slots != nil {
		select {
		case l.slots <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	done := make(chan struct{})
	var info os.FileInfo
	var err error
	go func() {
		info, err = Stat(name)
		if l != nil && l.slots != nil {
			<-l.slots
		}
		close(done)
	}()
	select {
	case <-done:
		return info, err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

var _ = sync.Once{}
var _ = time.Second
