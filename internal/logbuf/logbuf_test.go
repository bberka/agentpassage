package logbuf

import (
	"sync"
	"testing"
)

// Adding entries while subscribers come and go must neither race nor send on a
// channel Unsubscribe has just closed.
func TestAddWhileSubscribersLeave(t *testing.T) {
	b := New(100, "", nil)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				b.Info("test", "message")
			}
		}
	}()
	for i := 0; i < 500; i++ {
		id, ch := b.Subscribe()
		select {
		case <-ch:
		default:
		}
		b.Unsubscribe(id)
	}
	close(stop)
	wg.Wait()
}
