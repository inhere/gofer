package thread

import "github.com/inhere/gofer/internal/jobstore"

// StoreSeats resolves `seat:<name>` owners from the seat roster: the ACP job sitting in the
// active seat of that name in the project. A terminal seat, a vacant seat, an archived seat
// and an unknown name all report ok=false (the scheduler then falls back to a job).
type StoreSeats struct{ Store *jobstore.Store }

// SeatSession implements SeatResolver.
func (r StoreSeats) SeatSession(projectKey, seatName string) (string, bool) {
	list, err := r.Store.ListSeats(jobstore.SeatFilter{ProjectKey: projectKey})
	if err != nil {
		return "", false
	}
	for _, x := range list {
		if x.Name == seatName && x.ArchivedAt == 0 && x.Kind == jobstore.SeatKindACP && x.CurrentRef != "" {
			return x.CurrentRef, true
		}
	}
	return "", false
}
