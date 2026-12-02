package api

import (
	"context"
	"sync"
	"time"

	"bookingms/internal/service"
	"bookingms/internal/service/demo"
	"bookingms/internal/service/domain"
)

// stubStore is a test-only BookingStore double used by HTTP transport and auth unit tests.
type stubStore struct {
	mu           sync.Mutex
	ready        bool
	listErr      error
	reservations map[string]demo.Reservation
	idempotency  map[string]string
}

func newStubStore() *stubStore {
	return &stubStore{
		ready: true,
		reservations: map[string]demo.Reservation{
			"00000000-0000-4000-8000-200000000001": {
				Interval:                  demo.Interval{StartAt: "2026-11-10T22:00:00Z", EndAt: "2026-11-10T23:00:00Z"},
				ID:                        "00000000-0000-4000-8000-200000000001",
				ResourceID:                "00000000-0000-4000-8000-100000000001",
				Responsible:               demo.IdentityReference{Issuer: "demo", Subject: "user-001"},
				Status:                    "confirmed",
				CancellationNoticeSeconds: 7200,
				CancellationDeadline:      "2026-11-10T20:00:00Z",
				Version:                   1,
				CreatedAt:                 "2026-11-04T12:00:00Z",
				UpdatedAt:                 "2026-11-04T12:00:00Z",
			},
		},
		idempotency: map[string]string{},
	}
}

func (s *stubStore) Ready(context.Context) bool { return s.ready }

func (s *stubStore) ListResources(context.Context, bool, int32, int64) ([]demo.Resource, error) {
	return []demo.Resource{{ID: "00000000-0000-4000-8000-100000000001", Name: "Recurso 1", Enabled: true, TimeZone: "America/Santiago"}}, nil
}

func (s *stubStore) GetResourceDetail(_ context.Context, id string) (demo.ResourceDetail, error) {
	return demo.ResourceDetail{
		Resource: demo.Resource{ID: id, Name: "Recurso 1", Enabled: true, TimeZone: "America/Santiago"},
		Policy:   demo.ResourcePolicy{CancellationNoticeSeconds: 7200, MinDurationSeconds: 3600, MaxDurationSeconds: 7200, SlotDurationSeconds: 3600},
		WeeklySchedule: []demo.WeeklyScheduleRule{
			{DayOfWeek: 2, StartLocalTime: "08:00", EndLocalTime: "22:00"},
		},
		Closures:  []demo.ResourceClosure{},
		Version:   1,
		CreatedAt: "2026-11-01T10:00:00Z",
		UpdatedAt: "2026-11-01T10:00:00Z",
	}, nil
}

func (s *stubStore) CreateResource(_ context.Context, _ service.AuditContext, input service.CreateResourceInput, now time.Time) (demo.ResourceDetail, error) {
	return demo.ResourceDetail{
		Resource:       demo.Resource{ID: "00000000-0000-4000-8000-100000000099", Name: input.Name, Enabled: input.Enabled, TimeZone: input.TimeZone},
		Policy:         input.Policy,
		WeeklySchedule: input.WeeklySchedule,
		Closures:       []demo.ResourceClosure{},
		Version:        1,
		CreatedAt:      now.UTC().Format(time.RFC3339Nano),
		UpdatedAt:      now.UTC().Format(time.RFC3339Nano),
	}, nil
}

func (s *stubStore) UpdateResource(_ context.Context, _ service.AuditContext, id string, input service.UpdateResourceInput, now time.Time) (demo.ResourceDetail, error) {
	d, _ := s.GetResourceDetail(context.Background(), id)
	if input.Name != nil {
		d.Name = *input.Name
	}
	if input.Enabled != nil {
		d.Enabled = *input.Enabled
	}
	d.Version++
	d.UpdatedAt = now.UTC().Format(time.RFC3339Nano)
	return d, nil
}

func (s *stubStore) UpdateResourceSchedule(_ context.Context, _ service.AuditContext, id string, input service.UpdateResourceScheduleInput, now time.Time) (demo.ResourceDetail, error) {
	d, _ := s.GetResourceDetail(context.Background(), id)
	d.Policy = input.Policy
	d.WeeklySchedule = input.WeeklySchedule
	d.Version++
	d.UpdatedAt = now.UTC().Format(time.RFC3339Nano)
	return d, nil
}

func (s *stubStore) CreateResourceClosure(_ context.Context, _ service.AuditContext, resourceID string, input service.CreateResourceClosureInput, now time.Time) (demo.ResourceClosure, error) {
	return demo.ResourceClosure{
		Interval:   demo.Interval{StartAt: input.StartAt.UTC().Format(time.RFC3339Nano), EndAt: input.EndAt.UTC().Format(time.RFC3339Nano)},
		ID:         "00000000-0000-4000-8000-300000000099",
		ResourceID: resourceID,
		Reason:     input.Reason,
		CreatedAt:  now.UTC().Format(time.RFC3339Nano),
	}, nil
}

func (s *stubStore) DeleteResourceClosure(context.Context, service.AuditContext, string, string, time.Time) error {
	return nil
}

func (s *stubStore) GetAvailabilitySnapshot(_ context.Context, resourceID string, _, _ time.Time) (service.AvailabilitySnapshot, error) {
	return service.AvailabilitySnapshot{
		ResourceID: resourceID,
		Enabled:    true,
		TimeZone:   "America/Santiago",
		Policy:     domain.ResourcePolicy{CancellationNoticeSeconds: 7200, MinDurationSeconds: 3600, MaxDurationSeconds: 7200, SlotDurationSeconds: 3600},
		Rules:      []domain.WeeklyScheduleRule{{DayOfWeek: 2, StartLocalTime: "08:00", EndLocalTime: "22:00"}},
	}, nil
}

func (s *stubStore) ListReservations(context.Context, service.ReservationListFilter) ([]demo.Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listErr != nil {
		return nil, s.listErr
	}
	out := make([]demo.Reservation, 0, len(s.reservations))
	for _, r := range s.reservations {
		out = append(out, r)
	}
	return out, nil
}

func (s *stubStore) GetReservation(_ context.Context, id string, owner service.Principal) (demo.Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reservations[id]
	if !ok || (r.Responsible.Subject != "" && owner.Subject != "" && r.Responsible.Subject != owner.Subject && r.Responsible.Subject != "user-001") {
		return demo.Reservation{}, service.ErrReservationNotFound
	}
	if owner.Subject == "user-other" {
		return demo.Reservation{}, service.ErrReservationNotFound
	}
	return r, nil
}

func (s *stubStore) CreateReservation(ctx context.Context, audit service.AuditContext, input service.CreateReservationInput, now time.Time, confirmFn func(context.Context, demo.Reservation) error) (demo.Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res := demo.Reservation{
		Interval:                  demo.Interval{StartAt: input.StartAt.UTC().Format(time.RFC3339Nano), EndAt: input.EndAt.UTC().Format(time.RFC3339Nano)},
		ID:                        "00000000-0000-4000-8000-200000000099",
		ResourceID:                input.ResourceID,
		Responsible:               demo.IdentityReference{Issuer: audit.Actor.Issuer, Subject: audit.Actor.Subject},
		Status:                    "confirmed",
		CancellationNoticeSeconds: 7200,
		CancellationDeadline:      input.StartAt.Add(-2 * time.Hour).UTC().Format(time.RFC3339Nano),
		Version:                   1,
		CreatedAt:                 now.UTC().Format(time.RFC3339Nano),
		UpdatedAt:                 now.UTC().Format(time.RFC3339Nano),
	}
	if confirmFn != nil {
		if err := confirmFn(ctx, res); err != nil {
			return demo.Reservation{}, err
		}
	}
	s.reservations[res.ID] = res
	return res, nil
}

func (s *stubStore) UpdateReservation(_ context.Context, _ service.AuditContext, id string, input service.UpdateReservationInput, now time.Time) (demo.Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reservations[id]
	if !ok {
		return demo.Reservation{}, service.ErrReservationNotFound
	}
	if input.StartAt != nil {
		r.StartAt = input.StartAt.UTC().Format(time.RFC3339Nano)
	}
	if input.EndAt != nil {
		r.EndAt = input.EndAt.UTC().Format(time.RFC3339Nano)
	}
	r.Version++
	r.UpdatedAt = now.UTC().Format(time.RFC3339Nano)
	s.reservations[id] = r
	return r, nil
}

func (s *stubStore) CancelReservation(_ context.Context, _ service.AuditContext, id string, _ service.CancelReservationInput, now time.Time) (demo.Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reservations[id]
	if !ok {
		return demo.Reservation{}, service.ErrReservationNotFound
	}
	r.Status = "cancelled"
	r.Version++
	r.UpdatedAt = now.UTC().Format(time.RFC3339Nano)
	s.reservations[id] = r
	return r, nil
}
