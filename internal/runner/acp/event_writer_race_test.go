package acp

import (
	"sync"
	"testing"
)

// TestEventWriterWriteRacesClose: a permission request handled on the ACP client's read
// goroutine may write an event while Run's deferred Close runs on the job's goroutine.
// Under -race the unguarded file field failed this; a write after Close is dropped.
func TestEventWriterWriteRacesClose(t *testing.T) {
	for i := 0; i < 20; i++ {
		w, err := openEventWriter(t.TempDir(), false)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				w.write(map[string]any{"t": "permission", "n": j})
			}
		}()
		go func() {
			defer wg.Done()
			_ = w.Close()
		}()
		wg.Wait()
		w.write(map[string]any{"t": "after-close"})
		if err := w.Close(); err != nil {
			t.Fatalf("second Close: %v", err)
		}
	}
}
