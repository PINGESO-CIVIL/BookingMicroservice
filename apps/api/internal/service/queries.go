package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	"bookingms/internal/service/demo"
	"bookingms/internal/service/domain"
)

func (s *Service) listResources(ctx context.Context, input Input) (any, *Fault) {
	q := input.Query
	position, fault := readCursor(q)
	if fault != nil {
		return nil, fault
	}
	rows, err := s.store.ListResources(ctx, q.Enabled, int32(q.Limit+1), int64(position.Offset))
	if err != nil {
		return nil, mapError(err)
	}
	if rows == nil {
		rows = []demo.Resource{}
	}
	result := demo.Page[demo.Resource]{Items: rows}
	if len(rows) > q.Limit {
		result.Items = rows[:q.Limit]
		result.NextCursor = nextCursor(position, q.Limit)
	}
	return result, nil
}

func (s *Service) listReservations(ctx context.Context, admin bool, input Input) (any, *Fault) {
	q := input.Query
	position, fault := readCursor(q)
	if fault != nil {
		return nil, fault
	}
	rows, err := s.store.ListReservations(ctx, ReservationListFilter{
		Admin:      admin,
		Owner:      input.Principal,
		ResourceID: q.ResourceID,
		Status:     q.Status,
		From:       q.From,
		To:         q.To,
		PageSize:   int32(q.Limit + 1),
		Offset:     int64(position.Offset),
	})
	if err != nil {
		return nil, mapError(err)
	}
	if rows == nil {
		rows = []demo.Reservation{}
	}
	result := demo.Page[demo.Reservation]{Items: rows}
	if len(rows) > q.Limit {
		result.Items = rows[:q.Limit]
		result.NextCursor = nextCursor(position, q.Limit)
	}
	return result, nil
}

type cursor struct {
	Offset int    `json:"offset"`
	Query  string `json:"query"`
}

func readCursor(q Query) (cursor, *Fault) {
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(q.CursorScope)))
	if q.Cursor == "" {
		return cursor{Query: hash}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
	var c cursor
	if err != nil || json.Unmarshal(raw, &c) != nil || c.Query != hash || c.Offset <= 0 {
		return cursor{}, &Fault{Code: "INVALID_REQUEST", Message: "Cursor inválido para esta consulta."}
	}
	return c, nil
}

func nextCursor(position cursor, count int) *string {
	position.Offset += count
	raw, _ := json.Marshal(position)
	value := base64.RawURLEncoding.EncodeToString(raw)
	return &value
}

func (s *Service) availability(ctx context.Context, input Input, now time.Time) (any, *Fault) {
	from, to := input.Query.From, input.Query.To
	if from.IsZero() || to.IsZero() || !from.Before(to) || to.Sub(from) > 31*24*time.Hour {
		return nil, &Fault{Code: "INVALID_REQUEST", Message: "Consulta un rango válido de hasta 31 días."}
	}
	snapshot, err := s.store.GetAvailabilitySnapshot(ctx, input.ID, from.UTC(), to.UTC())
	if err != nil {
		return nil, mapError(err)
	}
	result := demo.Availability{
		ResourceID:          snapshot.ResourceID,
		Enabled:             snapshot.Enabled,
		TimeZone:            snapshot.TimeZone,
		From:                from.UTC().Format(time.RFC3339Nano),
		To:                  to.UTC().Format(time.RFC3339Nano),
		AvailableWindows:    []demo.Interval{},
		AvailableSlots:      []demo.Interval{},
		SlotDurationSeconds: snapshot.Policy.SlotDurationSeconds,
	}
	if !snapshot.Enabled {
		return result, nil
	}
	loc, err := domain.ValidateTimeZone(snapshot.TimeZone)
	if err != nil {
		return nil, &Fault{Code: "INTERNAL_ERROR", Message: "Zona horaria del recurso inválida."}
	}
	computed := domain.ComputeAvailability(loc, snapshot.Policy, snapshot.Rules, snapshot.Busy, from.UTC(), to.UTC(), now)
	for _, w := range computed.Windows {
		result.AvailableWindows = append(result.AvailableWindows, demo.Interval{
			StartAt: w.Start.UTC().Format(time.RFC3339Nano),
			EndAt:   w.End.UTC().Format(time.RFC3339Nano),
		})
	}
	for _, slot := range computed.Slots {
		result.AvailableSlots = append(result.AvailableSlots, demo.Interval{
			StartAt: slot.Start.UTC().Format(time.RFC3339Nano),
			EndAt:   slot.End.UTC().Format(time.RFC3339Nano),
		})
	}
	return result, nil
}
