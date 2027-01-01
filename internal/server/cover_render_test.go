package server

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Parallel requests for one cover and step render it once: the others wait for
// that render and share its result.
func TestRenderOnceSharesOneRender(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- renderOnce("cover.jpg|512", func() error {
				calls.Add(1)
				<-release
				return nil
			})
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("shared render failed: %v", err)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("render ran %d times, want 1", n)
	}
}

// When every render slot is taken, a new render waits coverRenderWait and is
// refused with ErrCoverBusy, without running.
func TestRenderRefusedWhenSlotsAreFull(t *testing.T) {
	for range coverRenderSlots {
		renderSlots <- struct{}{}
	}
	defer func() {
		for range coverRenderSlots {
			<-renderSlots
		}
	}()
	ran := false
	err := runInSlot(func() error { ran = true; return nil })
	if !errors.Is(err, ErrCoverBusy) {
		t.Fatalf("err = %v, want ErrCoverBusy", err)
	}
	if ran {
		t.Fatal("render ran without a slot")
	}
}

// A render that fails is reported to the caller, and the slot is released.
func TestRenderErrorReleasesSlot(t *testing.T) {
	want := errors.New("decode failed")
	if err := runInSlot(func() error { return want }); !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if len(renderSlots) != 0 {
		t.Fatalf("slot still held after a failed render: %d", len(renderSlots))
	}
}
