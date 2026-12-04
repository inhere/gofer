package jobstoretest

import (
	"path/filepath"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

// TestSeedProducesAnOpenableCurrentSchema: a seeded file opens as a store carrying
// the full schema (Open must find nothing to migrate), and a second Seed over it is
// a no-op so a test that reopens the same path sees what the earlier store wrote.
func TestSeedProducesAnOpenableCurrentSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "gofer.db")
	if err := Seed(path); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	st, err := jobstore.Open(path)
	if err != nil {
		t.Fatalf("Open after Seed: %v", err)
	}
	if err := st.UpsertJob(jobstore.JobRecord{
		ID: "j1", ProjectKey: "proj", Agent: "exec", Runner: "local", Status: "queued",
		ResultDir: t.TempDir(), StartedAt: 100, UpdatedAt: 100,
	}); err != nil {
		t.Fatalf("UpsertJob: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Seeding an existing database leaves it alone: the row above must survive.
	if err := Seed(path); err != nil {
		t.Fatalf("second Seed: %v", err)
	}
	reopened, err := jobstore.Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	got, ok, err := reopened.GetJob("j1")
	if err != nil || !ok {
		t.Fatalf("GetJob after second Seed = %+v, ok=%v, err=%v", got, ok, err)
	}
}

// TestOpenIsTheJobstoreOpenSignature: Open seeds then opens, so a test's own error
// handling and Close cleanup keep working.
func TestOpenIsTheJobstoreOpenSignature(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofer.db")
	st, err := Open(t, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, ok, err := st.GetJob("missing"); err != nil {
		t.Fatalf("GetJob on a seeded store: %v", err)
	} else if ok {
		t.Fatal("seeded store reported a job it never had")
	}
}
