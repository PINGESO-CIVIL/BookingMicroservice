package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"bookingms/internal/repository"
	"bookingms/internal/service"
	"bookingms/internal/service/demo"
	"bookingms/internal/service/domain"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
)

var emptyJSONObject = json.RawMessage(`{}`)

// Postgres uses BookingMS's own database.
type Postgres struct {
	db *sql.DB
}

func OpenPostgres(dsn string) (*Postgres, error) {
	if dsn == "" {
		return &Postgres{}, nil
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(10)
	db.SetConnMaxLifetime(5 * time.Minute)
	return &Postgres{db: db}, nil
}

func (p *Postgres) Ready(ctx context.Context) bool {
	if p.db == nil {
		return false
	}
	ready, err := repository.New(p.db).DatabaseReady(ctx)
	return err == nil && ready
}

func (p *Postgres) Close() error {
	if p.db == nil {
		return nil
	}
	return p.db.Close()
}

func (p *Postgres) ListResources(ctx context.Context, enabled bool, pageSize int32, offset int64) ([]demo.Resource, error) {
	if p.db == nil {
		return nil, errors.New("PostgreSQL no está configurado")
	}
	rows, err := repository.New(p.db).ListResources(ctx, repository.ListResourcesParams{
		Enabled:    enabled,
		PageSize:   pageSize,
		PageOffset: offset,
	})
	if err != nil {
		return nil, err
	}
	resources := make([]demo.Resource, 0, len(rows))
	for _, row := range rows {
		resources = append(resources, demo.Resource{
			ID:       row.ID.String(),
			Name:     row.Name,
			Enabled:  row.Enabled,
			TimeZone: row.TimeZone,
		})
	}
	return resources, nil
}

func (p *Postgres) GetResourceDetail(ctx context.Context, id string) (demo.ResourceDetail, error) {
	if p.db == nil {
		return demo.ResourceDetail{}, errors.New("PostgreSQL no está configurado")
	}
	resourceID, err := uuid.Parse(id)
	if err != nil {
		return demo.ResourceDetail{}, service.ErrResourceNotFound
	}
	q := repository.New(p.db)
	row, err := q.GetResource(ctx, resourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return demo.ResourceDetail{}, service.ErrResourceNotFound
	}
	if err != nil {
		return demo.ResourceDetail{}, err
	}
	return loadResourceDetail(ctx, q, row)
}

func (p *Postgres) CreateResource(ctx context.Context, audit service.AuditContext, input service.CreateResourceInput, now time.Time) (demo.ResourceDetail, error) {
	if p.db == nil {
		return demo.ResourceDetail{}, errors.New("PostgreSQL no está configurado")
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return demo.ResourceDetail{}, err
	}
	defer func() { _ = tx.Rollback() }()

	q := repository.New(tx)
	resourceID := uuid.New()
	extSys, extID := nullableExternalRef(input.ExternalReference)

	row, err := q.InsertResource(ctx, repository.InsertResourceParams{
		ID:                        resourceID,
		Name:                      input.Name,
		Enabled:                   input.Enabled,
		TimeZone:                  input.TimeZone,
		CancellationNoticeSeconds: input.Policy.CancellationNoticeSeconds,
		MinDurationSeconds:        input.Policy.MinDurationSeconds,
		MaxDurationSeconds:        input.Policy.MaxDurationSeconds,
		SlotDurationSeconds:       input.Policy.SlotDurationSeconds,
		ExternalRefSystem:         extSys,
		ExternalRefID:             extID,
		Attributes:                emptyJSONObject,
		CreatedAt:                 now.UTC(),
		UpdatedAt:                 now.UTC(),
	})
	if err != nil {
		return demo.ResourceDetail{}, err
	}
	for _, rule := range input.WeeklySchedule {
		if err := q.InsertScheduleRule(ctx, repository.InsertScheduleRuleParams{
			ID:             uuid.New(),
			ResourceID:     resourceID,
			DayOfWeek:      int16(rule.DayOfWeek),
			StartLocalTime: rule.StartLocalTime,
			EndLocalTime:   rule.EndLocalTime,
		}); err != nil {
			return demo.ResourceDetail{}, err
		}
	}
	if err := recordAudit(ctx, q, audit, "resource.created", "resource", resourceID, now, map[string]any{
		"name":     row.Name,
		"enabled":  row.Enabled,
		"timeZone": row.TimeZone,
		"version":  row.Version,
	}); err != nil {
		return demo.ResourceDetail{}, err
	}
	detail, err := loadResourceDetail(ctx, q, row)
	if err != nil {
		return demo.ResourceDetail{}, err
	}
	if err := tx.Commit(); err != nil {
		return demo.ResourceDetail{}, err
	}
	return detail, nil
}

func (p *Postgres) UpdateResource(ctx context.Context, audit service.AuditContext, id string, input service.UpdateResourceInput, now time.Time) (demo.ResourceDetail, error) {
	if p.db == nil {
		return demo.ResourceDetail{}, errors.New("PostgreSQL no está configurado")
	}
	resourceID, err := uuid.Parse(id)
	if err != nil {
		return demo.ResourceDetail{}, service.ErrResourceNotFound
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return demo.ResourceDetail{}, err
	}
	defer func() { _ = tx.Rollback() }()

	q := repository.New(tx)
	row, err := q.GetResourceForUpdate(ctx, resourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return demo.ResourceDetail{}, service.ErrResourceNotFound
	}
	if err != nil {
		return demo.ResourceDetail{}, err
	}
	if row.Version != input.ExpectedVersion {
		return demo.ResourceDetail{}, service.ErrResourceVersionConflict
	}

	name := row.Name
	if input.Name != nil {
		name = *input.Name
	}
	enabled := row.Enabled
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	tz := row.TimeZone
	if input.TimeZone != nil {
		tz = *input.TimeZone
	}
	policy := demo.ResourcePolicy{
		CancellationNoticeSeconds: row.CancellationNoticeSeconds,
		MinDurationSeconds:        row.MinDurationSeconds,
		MaxDurationSeconds:        row.MaxDurationSeconds,
		SlotDurationSeconds:       row.SlotDurationSeconds,
	}
	if input.Policy != nil {
		policy = *input.Policy
	}
	extSys, extID := row.ExternalRefSystem, row.ExternalRefID
	if input.ExternalReference != nil {
		extSys, extID = nullableExternalRef(input.ExternalReference)
	}

	// REQ-012: disabling a resource with future confirmed reservations is rejected.
	if row.Enabled && !enabled {
		future, err := q.ListFutureConfirmedReservations(ctx, repository.ListFutureConfirmedReservationsParams{
			ResourceID: resourceID,
			NowAt:      now.UTC(),
		})
		if err != nil {
			return demo.ResourceDetail{}, err
		}
		if len(future) > 0 {
			return demo.ResourceDetail{}, service.ErrResourceScheduleConflict
		}
	}

	// REQ-012: changing timeZone must still cover existing future confirmed reservations.
	if tz != row.TimeZone {
		newLoc, err := domain.ValidateTimeZone(tz)
		if err != nil {
			return demo.ResourceDetail{}, service.ErrPolicyViolation
		}
		rules, err := q.ListScheduleRules(ctx, resourceID)
		if err != nil {
			return demo.ResourceDetail{}, err
		}
		future, err := q.ListFutureConfirmedReservations(ctx, repository.ListFutureConfirmedReservationsParams{
			ResourceID: resourceID,
			NowAt:      now.UTC(),
		})
		if err != nil {
			return demo.ResourceDetail{}, err
		}
		domainRules := toDomainScheduleRules(rules)
		for _, res := range future {
			if !domain.IntervalCoveredBySchedule(newLoc, domainRules, res.StartAt, res.EndAt) {
				return demo.ResourceDetail{}, service.ErrResourceScheduleConflict
			}
		}
	}

	updated, err := q.UpdateResource(ctx, repository.UpdateResourceParams{
		Name:                      name,
		Enabled:                   enabled,
		TimeZone:                  tz,
		CancellationNoticeSeconds: policy.CancellationNoticeSeconds,
		MinDurationSeconds:        policy.MinDurationSeconds,
		MaxDurationSeconds:        policy.MaxDurationSeconds,
		SlotDurationSeconds:       policy.SlotDurationSeconds,
		ExternalRefSystem:         extSys,
		ExternalRefID:             extID,
		Attributes:                emptyJSONObject,
		UpdatedAt:                 now.UTC(),
		ID:                        resourceID,
		ExpectedVersion:           input.ExpectedVersion,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return demo.ResourceDetail{}, service.ErrResourceVersionConflict
	}
	if err != nil {
		return demo.ResourceDetail{}, err
	}
	if err := recordAudit(ctx, q, audit, "resource.updated", "resource", updated.ID, now, map[string]any{
		"name":     updated.Name,
		"enabled":  updated.Enabled,
		"timeZone": updated.TimeZone,
		"version":  updated.Version,
	}); err != nil {
		return demo.ResourceDetail{}, err
	}
	detail, err := loadResourceDetail(ctx, q, updated)
	if err != nil {
		return demo.ResourceDetail{}, err
	}
	if err := tx.Commit(); err != nil {
		return demo.ResourceDetail{}, err
	}
	return detail, nil
}

func (p *Postgres) UpdateResourceSchedule(ctx context.Context, audit service.AuditContext, id string, input service.UpdateResourceScheduleInput, now time.Time) (demo.ResourceDetail, error) {
	if p.db == nil {
		return demo.ResourceDetail{}, errors.New("PostgreSQL no está configurado")
	}
	resourceID, err := uuid.Parse(id)
	if err != nil {
		return demo.ResourceDetail{}, service.ErrResourceNotFound
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return demo.ResourceDetail{}, err
	}
	defer func() { _ = tx.Rollback() }()

	q := repository.New(tx)
	row, err := q.GetResourceForUpdate(ctx, resourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return demo.ResourceDetail{}, service.ErrResourceNotFound
	}
	if err != nil {
		return demo.ResourceDetail{}, err
	}
	if row.Version != input.ExpectedVersion {
		return demo.ResourceDetail{}, service.ErrResourceVersionConflict
	}

	loc, err := domain.ValidateTimeZone(row.TimeZone)
	if err != nil {
		return demo.ResourceDetail{}, service.ErrPolicyViolation
	}
	future, err := q.ListFutureConfirmedReservations(ctx, repository.ListFutureConfirmedReservationsParams{
		ResourceID: resourceID,
		NowAt:      now.UTC(),
	})
	if err != nil {
		return demo.ResourceDetail{}, err
	}
	newDomainRules := make([]domain.WeeklyScheduleRule, 0, len(input.WeeklySchedule))
	for _, r := range input.WeeklySchedule {
		newDomainRules = append(newDomainRules, domain.WeeklyScheduleRule{
			DayOfWeek:      r.DayOfWeek,
			StartLocalTime: r.StartLocalTime,
			EndLocalTime:   r.EndLocalTime,
		})
	}
	for _, res := range future {
		if !domain.IntervalCoveredBySchedule(loc, newDomainRules, res.StartAt, res.EndAt) {
			return demo.ResourceDetail{}, service.ErrResourceScheduleConflict
		}
	}

	if err := q.DeleteScheduleRules(ctx, resourceID); err != nil {
		return demo.ResourceDetail{}, err
	}
	for _, rule := range input.WeeklySchedule {
		if err := q.InsertScheduleRule(ctx, repository.InsertScheduleRuleParams{
			ID:             uuid.New(),
			ResourceID:     resourceID,
			DayOfWeek:      int16(rule.DayOfWeek),
			StartLocalTime: rule.StartLocalTime,
			EndLocalTime:   rule.EndLocalTime,
		}); err != nil {
			return demo.ResourceDetail{}, err
		}
	}

	updated, err := q.UpdateResource(ctx, repository.UpdateResourceParams{
		Name:                      row.Name,
		Enabled:                   row.Enabled,
		TimeZone:                  row.TimeZone,
		CancellationNoticeSeconds: input.Policy.CancellationNoticeSeconds,
		MinDurationSeconds:        input.Policy.MinDurationSeconds,
		MaxDurationSeconds:        input.Policy.MaxDurationSeconds,
		SlotDurationSeconds:       input.Policy.SlotDurationSeconds,
		ExternalRefSystem:         row.ExternalRefSystem,
		ExternalRefID:             row.ExternalRefID,
		Attributes:                row.Attributes,
		UpdatedAt:                 now.UTC(),
		ID:                        resourceID,
		ExpectedVersion:           input.ExpectedVersion,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return demo.ResourceDetail{}, service.ErrResourceVersionConflict
	}
	if err != nil {
		return demo.ResourceDetail{}, err
	}
	if err := recordAudit(ctx, q, audit, "resource.schedule_updated", "resource", updated.ID, now, map[string]any{
		"version":             updated.Version,
		"slotDurationSeconds": updated.SlotDurationSeconds,
		"rulesCount":          len(input.WeeklySchedule),
	}); err != nil {
		return demo.ResourceDetail{}, err
	}
	detail, err := loadResourceDetail(ctx, q, updated)
	if err != nil {
		return demo.ResourceDetail{}, err
	}
	if err := tx.Commit(); err != nil {
		return demo.ResourceDetail{}, err
	}
	return detail, nil
}

func (p *Postgres) CreateResourceClosure(ctx context.Context, audit service.AuditContext, resourceIDStr string, input service.CreateResourceClosureInput, now time.Time) (demo.ResourceClosure, error) {
	if p.db == nil {
		return demo.ResourceClosure{}, errors.New("PostgreSQL no está configurado")
	}
	resourceID, err := uuid.Parse(resourceIDStr)
	if err != nil {
		return demo.ResourceClosure{}, service.ErrResourceNotFound
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return demo.ResourceClosure{}, err
	}
	defer func() { _ = tx.Rollback() }()

	q := repository.New(tx)
	if _, err := q.GetResourceForUpdate(ctx, resourceID); errors.Is(err, sql.ErrNoRows) {
		return demo.ResourceClosure{}, service.ErrResourceNotFound
	} else if err != nil {
		return demo.ResourceClosure{}, err
	}

	overlap, err := q.HasOverlappingConfirmedReservation(ctx, repository.HasOverlappingConfirmedReservationParams{
		ResourceID: resourceID,
		RangeFrom:  input.StartAt.UTC(),
		RangeTo:    input.EndAt.UTC(),
	})
	if err != nil {
		return demo.ResourceClosure{}, err
	}
	if overlap {
		return demo.ResourceClosure{}, service.ErrResourceScheduleConflict
	}

	row, err := q.InsertClosure(ctx, repository.InsertClosureParams{
		ID:         uuid.New(),
		ResourceID: resourceID,
		StartAt:    input.StartAt.UTC(),
		EndAt:      input.EndAt.UTC(),
		Reason:     input.Reason,
		CreatedAt:  now.UTC(),
	})
	if err != nil {
		return demo.ResourceClosure{}, err
	}
	if err := recordAudit(ctx, q, audit, "resource_closure.created", "resource_closure", row.ID, now, map[string]any{
		"resourceId": resourceID.String(),
		"startAt":    row.StartAt.UTC().Format(time.RFC3339Nano),
		"endAt":      row.EndAt.UTC().Format(time.RFC3339Nano),
	}); err != nil {
		return demo.ResourceClosure{}, err
	}
	if err := tx.Commit(); err != nil {
		return demo.ResourceClosure{}, err
	}
	return toClosureDTO(row), nil
}

func (p *Postgres) DeleteResourceClosure(ctx context.Context, audit service.AuditContext, resourceIDStr, closureIDStr string, now time.Time) error {
	if p.db == nil {
		return errors.New("PostgreSQL no está configurado")
	}
	resourceID, err := uuid.Parse(resourceIDStr)
	if err != nil {
		return service.ErrResourceNotFound
	}
	closureID, err := uuid.Parse(closureIDStr)
	if err != nil {
		return service.ErrClosureNotFound
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	q := repository.New(tx)
	if _, err := q.GetResourceForUpdate(ctx, resourceID); errors.Is(err, sql.ErrNoRows) {
		return service.ErrResourceNotFound
	} else if err != nil {
		return err
	}
	affected, err := q.DeleteClosure(ctx, repository.DeleteClosureParams{
		ID:         closureID,
		ResourceID: resourceID,
	})
	if err != nil {
		return err
	}
	if affected == 0 {
		return service.ErrClosureNotFound
	}
	if err := recordAudit(ctx, q, audit, "resource_closure.deleted", "resource_closure", closureID, now, map[string]any{
		"resourceId": resourceID.String(),
	}); err != nil {
		return err
	}
	return tx.Commit()
}

func (p *Postgres) GetAvailabilitySnapshot(ctx context.Context, resourceIDStr string, from, to time.Time) (service.AvailabilitySnapshot, error) {
	if p.db == nil {
		return service.AvailabilitySnapshot{}, errors.New("PostgreSQL no está configurado")
	}
	resourceID, err := uuid.Parse(resourceIDStr)
	if err != nil {
		return service.AvailabilitySnapshot{}, service.ErrResourceNotFound
	}
	q := repository.New(p.db)
	res, err := q.GetResource(ctx, resourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return service.AvailabilitySnapshot{}, service.ErrResourceNotFound
	}
	if err != nil {
		return service.AvailabilitySnapshot{}, err
	}
	snapshot := service.AvailabilitySnapshot{
		ResourceID: res.ID.String(),
		Enabled:    res.Enabled,
		TimeZone:   res.TimeZone,
		Policy: domain.ResourcePolicy{
			CancellationNoticeSeconds: res.CancellationNoticeSeconds,
			MinDurationSeconds:        res.MinDurationSeconds,
			MaxDurationSeconds:        res.MaxDurationSeconds,
			SlotDurationSeconds:       res.SlotDurationSeconds,
		},
	}
	if !res.Enabled {
		return snapshot, nil
	}
	rules, err := q.ListScheduleRules(ctx, resourceID)
	if err != nil {
		return service.AvailabilitySnapshot{}, err
	}
	snapshot.Rules = toDomainScheduleRules(rules)

	closures, err := q.ListOverlappingClosures(ctx, repository.ListOverlappingClosuresParams{
		ResourceID: resourceID,
		RangeFrom:  from.UTC(),
		RangeTo:    to.UTC(),
	})
	if err != nil {
		return service.AvailabilitySnapshot{}, err
	}
	reservations, err := q.ListConfirmedReservationsInRange(ctx, repository.ListConfirmedReservationsInRangeParams{
		ResourceID: resourceID,
		RangeFrom:  from.UTC(),
		RangeTo:    to.UTC(),
	})
	if err != nil {
		return service.AvailabilitySnapshot{}, err
	}
	busy := make([]domain.Interval, 0, len(closures)+len(reservations))
	for _, c := range closures {
		busy = append(busy, domain.Interval{Start: c.StartAt.UTC(), End: c.EndAt.UTC()})
	}
	for _, r := range reservations {
		busy = append(busy, domain.Interval{Start: r.StartAt.UTC(), End: r.EndAt.UTC()})
	}
	snapshot.Busy = busy
	return snapshot, nil
}

func (p *Postgres) ListReservations(ctx context.Context, filter service.ReservationListFilter) ([]demo.Reservation, error) {
	if p.db == nil {
		return nil, errors.New("PostgreSQL no está configurado")
	}
	q := repository.New(p.db)
	var resourceID uuid.NullUUID
	if filter.ResourceID != "" {
		parsed, err := uuid.Parse(filter.ResourceID)
		if err != nil {
			return []demo.Reservation{}, nil
		}
		resourceID = uuid.NullUUID{UUID: parsed, Valid: true}
	}
	var status sql.NullString
	if filter.Status != "" {
		status = sql.NullString{String: filter.Status, Valid: true}
	}
	var rangeFrom, rangeTo sql.NullTime
	if !filter.From.IsZero() && !filter.To.IsZero() {
		rangeFrom = sql.NullTime{Time: filter.From.UTC(), Valid: true}
		rangeTo = sql.NullTime{Time: filter.To.UTC(), Valid: true}
	}

	var rows []repository.BookingmsReservation
	var err error
	if filter.Admin {
		rows, err = q.ListAdminReservations(ctx, repository.ListAdminReservationsParams{
			ResourceID: resourceID,
			Status:     status,
			RangeFrom:  rangeFrom,
			RangeTo:    rangeTo,
			PageSize:   filter.PageSize,
			PageOffset: filter.Offset,
		})
	} else {
		rows, err = q.ListPersonalReservations(ctx, repository.ListPersonalReservationsParams{
			ResponsibleIssuer:  filter.Owner.Issuer,
			ResponsibleSubject: filter.Owner.Subject,
			ResourceID:         resourceID,
			Status:             status,
			RangeFrom:          rangeFrom,
			RangeTo:            rangeTo,
			PageSize:           filter.PageSize,
			PageOffset:         filter.Offset,
		})
	}
	if err != nil {
		return nil, err
	}
	items := make([]demo.Reservation, 0, len(rows))
	for _, row := range rows {
		items = append(items, toReservationDTO(row))
	}
	return items, nil
}

func (p *Postgres) GetReservation(ctx context.Context, id string, owner service.Principal) (demo.Reservation, error) {
	if p.db == nil {
		return demo.Reservation{}, errors.New("PostgreSQL no está configurado")
	}
	reservationID, err := uuid.Parse(id)
	if err != nil {
		return demo.Reservation{}, service.ErrReservationNotFound
	}
	row, err := repository.New(p.db).GetReservationByOwner(ctx, repository.GetReservationByOwnerParams{
		ID:                 reservationID,
		ResponsibleIssuer:  owner.Issuer,
		ResponsibleSubject: owner.Subject,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return demo.Reservation{}, service.ErrReservationNotFound
	}
	if err != nil {
		return demo.Reservation{}, err
	}
	return toReservationDTO(row), nil
}

func (p *Postgres) CreateReservation(
	ctx context.Context,
	audit service.AuditContext,
	input service.CreateReservationInput,
	now time.Time,
	confirmFn func(ctx context.Context, reservation demo.Reservation) error,
) (demo.Reservation, error) {
	owner := audit.Actor
	if p.db == nil {
		return demo.Reservation{}, errors.New("PostgreSQL no está configurado")
	}
	resourceID, err := uuid.Parse(input.ResourceID)
	if err != nil {
		return demo.Reservation{}, service.ErrResourceNotFound
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return demo.Reservation{}, err
	}
	defer func() { _ = tx.Rollback() }()

	q := repository.New(tx)

	// 1. Check idempotency key for this owner.
	existingKey, err := q.GetIdempotencyKey(ctx, repository.GetIdempotencyKeyParams{
		ResponsibleIssuer:  owner.Issuer,
		ResponsibleSubject: owner.Subject,
		IdempotencyKey:     input.IdempotencyKey,
	})
	if err == nil {
		if existingKey.RequestHash != input.RequestHash {
			return demo.Reservation{}, service.ErrIdempotencyConflict
		}
		existingRes, err := q.GetReservationByID(ctx, existingKey.ReservationID)
		if err != nil {
			return demo.Reservation{}, err
		}
		return toReservationDTO(existingRes), nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return demo.Reservation{}, err
	}

	// 2. Lock resource row to serialize booking & administrative changes.
	res, err := q.GetResourceForUpdate(ctx, resourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return demo.Reservation{}, service.ErrResourceNotFound
	}
	if err != nil {
		return demo.Reservation{}, err
	}
	if !res.Enabled {
		return demo.Reservation{}, service.ErrResourceUnavailable
	}

	// 3. Validate slot alignment against resource policy and weekly schedule.
	loc, err := domain.ValidateTimeZone(res.TimeZone)
	if err != nil {
		return demo.Reservation{}, service.ErrPolicyViolation
	}
	rules, err := q.ListScheduleRules(ctx, resourceID)
	if err != nil {
		return demo.Reservation{}, err
	}
	policy := domain.ResourcePolicy{
		CancellationNoticeSeconds: res.CancellationNoticeSeconds,
		MinDurationSeconds:        res.MinDurationSeconds,
		MaxDurationSeconds:        res.MaxDurationSeconds,
		SlotDurationSeconds:       res.SlotDurationSeconds,
	}
	if !domain.IsValidSlotForResource(loc, policy, toDomainScheduleRules(rules), input.StartAt.UTC(), input.EndAt.UTC()) {
		return demo.Reservation{}, service.ErrPolicyViolation
	}

	// 4. Reject overlaps with closures or confirmed reservations.
	closures, err := q.ListOverlappingClosures(ctx, repository.ListOverlappingClosuresParams{
		ResourceID: resourceID,
		RangeFrom:  input.StartAt.UTC(),
		RangeTo:    input.EndAt.UTC(),
	})
	if err != nil {
		return demo.Reservation{}, err
	}
	if len(closures) > 0 {
		return demo.Reservation{}, service.ErrResourceUnavailable
	}
	overlap, err := q.HasOverlappingConfirmedReservation(ctx, repository.HasOverlappingConfirmedReservationParams{
		ResourceID: resourceID,
		RangeFrom:  input.StartAt.UTC(),
		RangeTo:    input.EndAt.UTC(),
	})
	if err != nil {
		return demo.Reservation{}, err
	}
	if overlap {
		return demo.Reservation{}, service.ErrResourceUnavailable
	}

	// 5. Insert reservation + idempotency key inside the transaction.
	reservationID := uuid.New()
	inserted, err := q.InsertReservation(ctx, repository.InsertReservationParams{
		ID:                        reservationID,
		ResourceID:                resourceID,
		ResponsibleIssuer:         owner.Issuer,
		ResponsibleSubject:        owner.Subject,
		StartAt:                   input.StartAt.UTC(),
		EndAt:                     input.EndAt.UTC(),
		Attributes:                emptyJSONObject,
		CancellationNoticeSeconds: res.CancellationNoticeSeconds,
		CreatedAt:                 now.UTC(),
		UpdatedAt:                 now.UTC(),
	})
	if err != nil {
		if isPgCode(err, "23P01") {
			return demo.Reservation{}, service.ErrResourceUnavailable
		}
		return demo.Reservation{}, err
	}
	if err := q.InsertIdempotencyKey(ctx, repository.InsertIdempotencyKeyParams{
		ResponsibleIssuer:  owner.Issuer,
		ResponsibleSubject: owner.Subject,
		IdempotencyKey:     input.IdempotencyKey,
		RequestHash:        input.RequestHash,
		ReservationID:      reservationID,
		CreatedAt:          now.UTC(),
	}); err != nil {
		if isPgCode(err, "23505") {
			return demo.Reservation{}, service.ErrIdempotencyConflict
		}
		return demo.Reservation{}, err
	}

	dto := toReservationDTO(inserted)

	if err := recordAudit(ctx, q, audit, "reservation.created", "reservation", reservationID, now, map[string]any{
		"resourceId": resourceID.String(),
		"startAt":    dto.StartAt,
		"endAt":      dto.EndAt,
		"version":    dto.Version,
	}); err != nil {
		return demo.Reservation{}, err
	}

	// 6. Confirm with external service before committing PostgreSQL transaction.
	if confirmFn != nil {
		if err := confirmFn(ctx, dto); err != nil {
			return demo.Reservation{}, err
		}
	}

	if err := tx.Commit(); err != nil {
		return demo.Reservation{}, err
	}
	return dto, nil
}

func (p *Postgres) UpdateReservation(ctx context.Context, audit service.AuditContext, id string, input service.UpdateReservationInput, now time.Time) (demo.Reservation, error) {
	owner := audit.Actor
	if p.db == nil {
		return demo.Reservation{}, errors.New("PostgreSQL no está configurado")
	}
	reservationID, err := uuid.Parse(id)
	if err != nil {
		return demo.Reservation{}, service.ErrReservationNotFound
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return demo.Reservation{}, err
	}
	defer func() { _ = tx.Rollback() }()

	q := repository.New(tx)
	row, err := q.GetReservationByOwnerForUpdate(ctx, repository.GetReservationByOwnerForUpdateParams{
		ID:                 reservationID,
		ResponsibleIssuer:  owner.Issuer,
		ResponsibleSubject: owner.Subject,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return demo.Reservation{}, service.ErrReservationNotFound
	}
	if err != nil {
		return demo.Reservation{}, err
	}
	if row.Status == "cancelled" {
		return demo.Reservation{}, service.ErrReservationStateConflict
	}
	if row.Version != input.ExpectedVersion {
		return demo.Reservation{}, service.ErrReservationVersionConflict
	}
	started, windowClosed := domain.CanModifyOrCancel(row.StartAt, row.CancellationNoticeSeconds, now.UTC())
	if started {
		return demo.Reservation{}, service.ErrAlreadyStarted
	}

	newResourceID := row.ResourceID
	if input.ResourceID != nil {
		parsed, err := uuid.Parse(*input.ResourceID)
		if err != nil {
			return demo.Reservation{}, service.ErrResourceNotFound
		}
		newResourceID = parsed
	}
	newStart := row.StartAt.UTC()
	if input.StartAt != nil {
		newStart = input.StartAt.UTC()
	}
	newEnd := row.EndAt.UTC()
	if input.EndAt != nil {
		newEnd = input.EndAt.UTC()
	}

	scheduleOrResourceChanged := newResourceID != row.ResourceID || !newStart.Equal(row.StartAt.UTC()) || !newEnd.Equal(row.EndAt.UTC())
	if scheduleOrResourceChanged {
		if windowClosed {
			return demo.Reservation{}, service.ErrCancellationWindowClosed
		}
		if !newStart.Before(newEnd) || !newStart.After(now.UTC()) {
			return demo.Reservation{}, service.ErrInvalidInterval
		}

		// Lock resource(s) in deterministic UUID order to prevent deadlocks.
		var targetRes repository.BookingmsResource
		if newResourceID == row.ResourceID {
			targetRes, err = q.GetResourceForUpdate(ctx, newResourceID)
			if errors.Is(err, sql.ErrNoRows) {
				return demo.Reservation{}, service.ErrResourceNotFound
			}
			if err != nil {
				return demo.Reservation{}, err
			}
		} else {
			first, second := row.ResourceID, newResourceID
			if second.String() < first.String() {
				first, second = second, first
			}
			for _, lockID := range []uuid.UUID{first, second} {
				locked, err := q.GetResourceForUpdate(ctx, lockID)
				if errors.Is(err, sql.ErrNoRows) {
					return demo.Reservation{}, service.ErrResourceNotFound
				}
				if err != nil {
					return demo.Reservation{}, err
				}
				if lockID == newResourceID {
					targetRes = locked
				}
			}
		}

		if !targetRes.Enabled {
			return demo.Reservation{}, service.ErrResourceUnavailable
		}
		loc, err := domain.ValidateTimeZone(targetRes.TimeZone)
		if err != nil {
			return demo.Reservation{}, service.ErrPolicyViolation
		}
		rules, err := q.ListScheduleRules(ctx, newResourceID)
		if err != nil {
			return demo.Reservation{}, err
		}
		policy := domain.ResourcePolicy{
			CancellationNoticeSeconds: targetRes.CancellationNoticeSeconds,
			MinDurationSeconds:        targetRes.MinDurationSeconds,
			MaxDurationSeconds:        targetRes.MaxDurationSeconds,
			SlotDurationSeconds:       targetRes.SlotDurationSeconds,
		}
		if !domain.IsValidSlotForResource(loc, policy, toDomainScheduleRules(rules), newStart, newEnd) {
			return demo.Reservation{}, service.ErrPolicyViolation
		}
		closures, err := q.ListOverlappingClosures(ctx, repository.ListOverlappingClosuresParams{
			ResourceID: newResourceID,
			RangeFrom:  newStart,
			RangeTo:    newEnd,
		})
		if err != nil {
			return demo.Reservation{}, err
		}
		if len(closures) > 0 {
			return demo.Reservation{}, service.ErrResourceUnavailable
		}
		overlap, err := q.HasOverlappingConfirmedReservation(ctx, repository.HasOverlappingConfirmedReservationParams{
			ResourceID: newResourceID,
			RangeFrom:  newStart,
			RangeTo:    newEnd,
			ExcludeID:  uuid.NullUUID{UUID: row.ID, Valid: true},
		})
		if err != nil {
			return demo.Reservation{}, err
		}
		if overlap {
			return demo.Reservation{}, service.ErrResourceUnavailable
		}
	}

	updated, err := q.UpdateReservation(ctx, repository.UpdateReservationParams{
		ResourceID:      newResourceID,
		StartAt:         newStart,
		EndAt:           newEnd,
		Attributes:      emptyJSONObject,
		UpdatedAt:       now.UTC(),
		ID:              row.ID,
		ExpectedVersion: input.ExpectedVersion,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return demo.Reservation{}, service.ErrReservationVersionConflict
	}
	if err != nil {
		if isPgCode(err, "23P01") {
			return demo.Reservation{}, service.ErrResourceUnavailable
		}
		return demo.Reservation{}, err
	}
	dto := toReservationDTO(updated)
	if err := recordAudit(ctx, q, audit, "reservation.updated", "reservation", updated.ID, now, map[string]any{
		"resourceId": dto.ResourceID,
		"startAt":    dto.StartAt,
		"endAt":      dto.EndAt,
		"version":    dto.Version,
	}); err != nil {
		return demo.Reservation{}, err
	}
	if err := tx.Commit(); err != nil {
		return demo.Reservation{}, err
	}
	return dto, nil
}

func (p *Postgres) CancelReservation(ctx context.Context, audit service.AuditContext, id string, input service.CancelReservationInput, now time.Time) (demo.Reservation, error) {
	owner := audit.Actor
	if p.db == nil {
		return demo.Reservation{}, errors.New("PostgreSQL no está configurado")
	}
	reservationID, err := uuid.Parse(id)
	if err != nil {
		return demo.Reservation{}, service.ErrReservationNotFound
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return demo.Reservation{}, err
	}
	defer func() { _ = tx.Rollback() }()

	q := repository.New(tx)
	row, err := q.GetReservationByOwnerForUpdate(ctx, repository.GetReservationByOwnerForUpdateParams{
		ID:                 reservationID,
		ResponsibleIssuer:  owner.Issuer,
		ResponsibleSubject: owner.Subject,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return demo.Reservation{}, service.ErrReservationNotFound
	}
	if err != nil {
		return demo.Reservation{}, err
	}
	// Idempotent cancellation: already cancelled returns 200 without modifying version or re-evaluating deadline.
	if row.Status == "cancelled" {
		return toReservationDTO(row), nil
	}
	if row.Version != input.ExpectedVersion {
		return demo.Reservation{}, service.ErrReservationVersionConflict
	}
	started, windowClosed := domain.CanModifyOrCancel(row.StartAt, row.CancellationNoticeSeconds, now.UTC())
	if started {
		return demo.Reservation{}, service.ErrAlreadyStarted
	}
	if windowClosed {
		return demo.Reservation{}, service.ErrCancellationWindowClosed
	}

	cancelled, err := q.CancelReservation(ctx, repository.CancelReservationParams{
		UpdatedAt:       now.UTC(),
		ID:              row.ID,
		ExpectedVersion: input.ExpectedVersion,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return demo.Reservation{}, service.ErrReservationVersionConflict
	}
	if err != nil {
		return demo.Reservation{}, err
	}
	dto := toReservationDTO(cancelled)
	if err := recordAudit(ctx, q, audit, "reservation.cancelled", "reservation", cancelled.ID, now, map[string]any{
		"resourceId": dto.ResourceID,
		"version":    dto.Version,
	}); err != nil {
		return demo.Reservation{}, err
	}
	if err := tx.Commit(); err != nil {
		return demo.Reservation{}, err
	}
	return dto, nil
}

func recordAudit(
	ctx context.Context,
	q *repository.Queries,
	audit service.AuditContext,
	action, entityType string,
	entityID uuid.UUID,
	now time.Time,
	details map[string]any,
) error {
	rawDetails := emptyJSONObject
	if len(details) > 0 {
		encoded, err := json.Marshal(details)
		if err != nil {
			return err
		}
		rawDetails = encoded
	}
	var reqID sql.NullString
	if audit.RequestID != "" {
		reqID = sql.NullString{String: audit.RequestID, Valid: true}
	}
	return q.InsertAuditLog(ctx, repository.InsertAuditLogParams{
		ID:           uuid.New(),
		OccurredAt:   now.UTC(),
		ActorIssuer:  audit.Actor.Issuer,
		ActorSubject: audit.Actor.Subject,
		Action:       action,
		EntityType:   entityType,
		EntityID:     entityID,
		RequestID:    reqID,
		Details:      rawDetails,
	})
}

func loadResourceDetail(ctx context.Context, q *repository.Queries, row repository.BookingmsResource) (demo.ResourceDetail, error) {
	rules, err := q.ListScheduleRules(ctx, row.ID)
	if err != nil {
		return demo.ResourceDetail{}, err
	}
	closures, err := q.ListClosures(ctx, row.ID)
	if err != nil {
		return demo.ResourceDetail{}, err
	}
	weekly := make([]demo.WeeklyScheduleRule, 0, len(rules))
	for _, r := range rules {
		weekly = append(weekly, demo.WeeklyScheduleRule{
			DayOfWeek:      int(r.DayOfWeek),
			StartLocalTime: r.StartLocalTime,
			EndLocalTime:   r.EndLocalTime,
		})
	}
	closureDTOs := make([]demo.ResourceClosure, 0, len(closures))
	for _, c := range closures {
		closureDTOs = append(closureDTOs, toClosureDTO(c))
	}
	var extRef *demo.ExternalReference
	if row.ExternalRefSystem.Valid && row.ExternalRefID.Valid {
		extRef = &demo.ExternalReference{
			System: row.ExternalRefSystem.String,
			ID:     row.ExternalRefID.String,
		}
	}
	return demo.ResourceDetail{
		Resource: demo.Resource{
			ID:       row.ID.String(),
			Name:     row.Name,
			Enabled:  row.Enabled,
			TimeZone: row.TimeZone,
		},
		Policy: demo.ResourcePolicy{
			CancellationNoticeSeconds: row.CancellationNoticeSeconds,
			MinDurationSeconds:        row.MinDurationSeconds,
			MaxDurationSeconds:        row.MaxDurationSeconds,
			SlotDurationSeconds:       row.SlotDurationSeconds,
		},
		WeeklySchedule:    weekly,
		Closures:          closureDTOs,
		ExternalReference: extRef,
		Version:           row.Version,
		CreatedAt:         row.CreatedAt.UTC().Format(time.RFC3339Nano),
		UpdatedAt:         row.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}, nil
}

func toClosureDTO(c repository.BookingmsResourceClosure) demo.ResourceClosure {
	return demo.ResourceClosure{
		Interval: demo.Interval{
			StartAt: c.StartAt.UTC().Format(time.RFC3339Nano),
			EndAt:   c.EndAt.UTC().Format(time.RFC3339Nano),
		},
		ID:         c.ID.String(),
		ResourceID: c.ResourceID.String(),
		Reason:     c.Reason,
		CreatedAt:  c.CreatedAt.UTC().Format(time.RFC3339Nano),
	}
}

func toReservationDTO(r repository.BookingmsReservation) demo.Reservation {
	startUTC := r.StartAt.UTC()
	deadline := startUTC.Add(-time.Duration(r.CancellationNoticeSeconds) * time.Second)
	return demo.Reservation{
		Interval: demo.Interval{
			StartAt: startUTC.Format(time.RFC3339Nano),
			EndAt:   r.EndAt.UTC().Format(time.RFC3339Nano),
		},
		ID:         r.ID.String(),
		ResourceID: r.ResourceID.String(),
		Responsible: demo.IdentityReference{
			Issuer:  r.ResponsibleIssuer,
			Subject: r.ResponsibleSubject,
		},
		Status:                    r.Status,
		CancellationNoticeSeconds: r.CancellationNoticeSeconds,
		CancellationDeadline:      deadline.UTC().Format(time.RFC3339Nano),
		Version:                   r.Version,
		CreatedAt:                 r.CreatedAt.UTC().Format(time.RFC3339Nano),
		UpdatedAt:                 r.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
}

func toDomainScheduleRules(rules []repository.BookingmsResourceScheduleRule) []domain.WeeklyScheduleRule {
	out := make([]domain.WeeklyScheduleRule, 0, len(rules))
	for _, r := range rules {
		out = append(out, domain.WeeklyScheduleRule{
			DayOfWeek:      int(r.DayOfWeek),
			StartLocalTime: r.StartLocalTime,
			EndLocalTime:   r.EndLocalTime,
		})
	}
	return out
}

func nullableExternalRef(ref *demo.ExternalReference) (sql.NullString, sql.NullString) {
	if ref == nil {
		return sql.NullString{}, sql.NullString{}
	}
	return sql.NullString{String: ref.System, Valid: true}, sql.NullString{String: ref.ID, Valid: true}
}

func isPgCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}
