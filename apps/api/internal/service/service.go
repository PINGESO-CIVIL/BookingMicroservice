// Package service coordinates the BookingMS use cases.
package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"bookingms/internal/service/demo"
	"bookingms/internal/service/domain"
)

// Domain/store sentinel errors translated into contract Faults by Service.
var (
	ErrResourceNotFound           = errors.New("resource not found")
	ErrReservationNotFound        = errors.New("reservation not found")
	ErrClosureNotFound            = errors.New("closure not found")
	ErrResourceVersionConflict    = errors.New("resource version conflict")
	ErrResourceScheduleConflict   = errors.New("resource schedule conflict")
	ErrResourceUnavailable        = errors.New("resource unavailable")
	ErrReservationVersionConflict = errors.New("reservation version conflict")
	ErrReservationStateConflict   = errors.New("reservation state conflict")
	ErrIdempotencyConflict        = errors.New("idempotency key conflict")
	ErrInvalidInterval            = errors.New("invalid interval")
	ErrAlreadyStarted             = errors.New("reservation already started")
	ErrCancellationWindowClosed   = errors.New("cancellation window closed")
	ErrPolicyViolation            = errors.New("policy violation")
	ErrExternalConfirmation       = errors.New("external confirmation failed")
)

// Principal identifies the authenticated caller derived from JWT or dev credentials.
type Principal struct {
	Issuer  string
	Subject string
	Email   string
	IsAdmin bool
}

// AuditContext carries who triggered a business mutation and its correlation RequestID.
type AuditContext struct {
	Actor     Principal
	RequestID string
}

// AvailabilitySnapshot holds the persisted data required to calculate resource availability.
type AvailabilitySnapshot struct {
	ResourceID string
	Enabled    bool
	TimeZone   string
	Policy     domain.ResourcePolicy
	Rules      []domain.WeeklyScheduleRule
	Busy       []domain.Interval
}

// CreateResourceInput holds validated fields for POST /api/v1/recursos.
type CreateResourceInput struct {
	Name              string
	Enabled           bool
	TimeZone          string
	Policy            demo.ResourcePolicy
	ExternalReference *demo.ExternalReference
	WeeklySchedule    []demo.WeeklyScheduleRule
}

// UpdateResourceInput holds validated fields for PATCH /api/v1/recursos/{id}.
type UpdateResourceInput struct {
	ExpectedVersion   int64
	Name              *string
	Enabled           *bool
	TimeZone          *string
	Policy            *demo.ResourcePolicy
	ExternalReference *demo.ExternalReference
}

// UpdateResourceScheduleInput holds validated fields for PUT /api/v1/recursos/{id}/horarios.
type UpdateResourceScheduleInput struct {
	ExpectedVersion int64
	Policy          demo.ResourcePolicy
	WeeklySchedule  []demo.WeeklyScheduleRule
}

// CreateResourceClosureInput holds validated fields for POST /api/v1/recursos/{id}/bloqueos.
type CreateResourceClosureInput struct {
	StartAt time.Time
	EndAt   time.Time
	Reason  string
}

// CreateReservationInput holds validated fields for POST /api/v1/reservas.
type CreateReservationInput struct {
	ResourceID     string
	StartAt        time.Time
	EndAt          time.Time
	IdempotencyKey string
	RequestHash    string
}

// UpdateReservationInput holds validated fields for PATCH /api/v1/reservas/{id}.
type UpdateReservationInput struct {
	ExpectedVersion int64
	ResourceID      *string
	StartAt         *time.Time
	EndAt           *time.Time
	ReplaceAttrs    bool
}

// CancelReservationInput holds validated fields for POST /api/v1/reservas/{id}/cancelaciones.
type CancelReservationInput struct {
	ExpectedVersion int64
}

// ReservationListFilter filters personal or admin reservation queries.
type ReservationListFilter struct {
	Admin      bool
	Owner      Principal
	ResourceID string
	Status     string
	From       time.Time
	To         time.Time
	PageSize   int32
	Offset     int64
}

// BookingStore defines the persistent storage operations required by Service.
type BookingStore interface {
	Ready(ctx context.Context) bool

	ListResources(ctx context.Context, enabled bool, pageSize int32, offset int64) ([]demo.Resource, error)
	GetResourceDetail(ctx context.Context, id string) (demo.ResourceDetail, error)
	CreateResource(ctx context.Context, audit AuditContext, input CreateResourceInput, now time.Time) (demo.ResourceDetail, error)
	UpdateResource(ctx context.Context, audit AuditContext, id string, input UpdateResourceInput, now time.Time) (demo.ResourceDetail, error)
	UpdateResourceSchedule(ctx context.Context, audit AuditContext, id string, input UpdateResourceScheduleInput, now time.Time) (demo.ResourceDetail, error)
	CreateResourceClosure(ctx context.Context, audit AuditContext, resourceID string, input CreateResourceClosureInput, now time.Time) (demo.ResourceClosure, error)
	DeleteResourceClosure(ctx context.Context, audit AuditContext, resourceID, closureID string, now time.Time) error
	GetAvailabilitySnapshot(ctx context.Context, resourceID string, from, to time.Time) (AvailabilitySnapshot, error)

	ListReservations(ctx context.Context, filter ReservationListFilter) ([]demo.Reservation, error)
	GetReservation(ctx context.Context, id string, owner Principal) (demo.Reservation, error)
	CreateReservation(
		ctx context.Context,
		audit AuditContext,
		input CreateReservationInput,
		now time.Time,
		confirmFn func(ctx context.Context, reservation demo.Reservation) error,
	) (demo.Reservation, error)
	UpdateReservation(ctx context.Context, audit AuditContext, id string, input UpdateReservationInput, now time.Time) (demo.Reservation, error)
	CancelReservation(ctx context.Context, audit AuditContext, id string, input CancelReservationInput, now time.Time) (demo.Reservation, error)
}

type Confirmation struct {
	Authorization  string
	RequestID      string
	IdempotencyKey [16]byte
	Recipient      string
	StartAt        string
	EndAt          string
}

type ConfirmationNotifier interface {
	Confirm(context.Context, Confirmation) error
}

type Service struct {
	store    BookingStore
	notifier ConfirmationNotifier
	now      func() time.Time
}

func New(store BookingStore) *Service {
	return &Service{
		store: store,
		now:   func() time.Time { return time.Now().UTC() },
	}
}

// SetNotifier connects the external notifications service (G10) before the server starts.
func (s *Service) SetNotifier(notifier ConfirmationNotifier) {
	s.notifier = notifier
}

// SetClock overrides the wall clock for deterministic tests.
func (s *Service) SetClock(now func() time.Time) {
	if now != nil {
		s.now = now
	}
}

type Operation string

type Input struct {
	ID           string
	ClosureID    string
	Principal    Principal
	RequestID    string
	Query        Query
	Body         any
	Confirmation Confirmation
	Idempotency  string
}

type Query struct {
	Enabled     bool
	Status      string
	ResourceID  string
	From, To    time.Time
	Limit       int
	Cursor      string
	CursorScope string
}

// Fault represents a structured contract error returned by the service layer.
type Fault struct {
	Code    string
	Message string
	Details []demo.ErrorDetail
}

func (s *Service) Ready(ctx context.Context) bool {
	if s.store == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return s.store.Ready(ctx)
}

func (s *Service) Authorize(adminOnly bool, principal Principal) *Fault {
	if principal.Subject == "" || principal.Issuer == "" {
		return &Fault{Code: "UNAUTHENTICATED", Message: "Se requiere autenticación."}
	}
	if adminOnly && !principal.IsAdmin {
		return &Fault{Code: "FORBIDDEN", Message: "Operación no autorizada."}
	}
	return nil
}

func (s *Service) Execute(ctx context.Context, operation Operation, input Input) (any, *Fault) {
	if s.store == nil {
		return nil, &Fault{Code: "SERVICE_UNAVAILABLE", Message: "Base de datos no disponible."}
	}
	now := s.now().UTC()

	switch operation {
	case "listResources":
		return s.listResources(ctx, input)
	case "createResource":
		return s.createResource(ctx, input, now)
	case "getResource":
		res, err := s.store.GetResourceDetail(ctx, input.ID)
		if err != nil {
			return nil, mapError(err)
		}
		return res, nil
	case "updateResource":
		return s.updateResource(ctx, input, now)
	case "updateResourceSchedule":
		return s.updateResourceSchedule(ctx, input, now)
	case "createResourceClosure":
		return s.createResourceClosure(ctx, input, now)
	case "deleteResourceClosure":
		audit := AuditContext{Actor: input.Principal, RequestID: input.RequestID}
		if err := s.store.DeleteResourceClosure(ctx, audit, input.ID, input.ClosureID, now); err != nil {
			return nil, mapError(err)
		}
		return nil, nil
	case "getResourceAvailability":
		return s.availability(ctx, input, now)
	case "listReservations":
		return s.listReservations(ctx, false, input)
	case "listAdminReservations":
		return s.listReservations(ctx, true, input)
	case "getReservation":
		res, err := s.store.GetReservation(ctx, input.ID, input.Principal)
		if err != nil {
			return nil, mapError(err)
		}
		return res, nil
	case "createReservation":
		return s.createReservation(ctx, input, now)
	case "updateReservation":
		return s.updateReservation(ctx, input, now)
	case "cancelReservation":
		return s.cancelReservation(ctx, input, now)
	default:
		return nil, &Fault{Code: "INVALID_REQUEST", Message: "Operación no admitida."}
	}
}

func (s *Service) createResource(ctx context.Context, input Input, now time.Time) (any, *Fault) {
	req, ok := input.Body.(CreateResourceInput)
	if !ok {
		return nil, &Fault{Code: "INVALID_REQUEST", Message: "Solicitud inválida."}
	}
	if _, err := domain.ValidateTimeZone(req.TimeZone); err != nil {
		return nil, &Fault{Code: "POLICY_VIOLATION", Message: "La zona horaria IANA no es válida."}
	}
	if err := domain.ValidatePolicy(toDomainPolicy(req.Policy)); err != nil {
		return nil, &Fault{Code: "POLICY_VIOLATION", Message: err.Error()}
	}
	if invalidInterval, policyViolation := domain.ValidateScheduleRules(toDomainRules(req.WeeklySchedule)); invalidInterval || policyViolation {
		if invalidInterval {
			return nil, &Fault{Code: "POLICY_VIOLATION", Message: "Cada franja semanal debe tener apertura anterior al cierre."}
		}
		return nil, &Fault{Code: "POLICY_VIOLATION", Message: "Las franjas semanales no pueden solaparse en el mismo día."}
	}
	res, err := s.store.CreateResource(ctx, AuditContext{Actor: input.Principal, RequestID: input.RequestID}, req, now)
	if err != nil {
		return nil, mapError(err)
	}
	return res, nil
}

func (s *Service) updateResource(ctx context.Context, input Input, now time.Time) (any, *Fault) {
	req, ok := input.Body.(UpdateResourceInput)
	if !ok {
		return nil, &Fault{Code: "INVALID_REQUEST", Message: "Solicitud inválida."}
	}
	if req.TimeZone != nil {
		if _, err := domain.ValidateTimeZone(*req.TimeZone); err != nil {
			return nil, &Fault{Code: "POLICY_VIOLATION", Message: "La zona horaria IANA no es válida."}
		}
	}
	if req.Policy != nil {
		if err := domain.ValidatePolicy(toDomainPolicy(*req.Policy)); err != nil {
			return nil, &Fault{Code: "POLICY_VIOLATION", Message: err.Error()}
		}
	}
	res, err := s.store.UpdateResource(ctx, AuditContext{Actor: input.Principal, RequestID: input.RequestID}, input.ID, req, now)
	if err != nil {
		return nil, mapError(err)
	}
	return res, nil
}

func (s *Service) updateResourceSchedule(ctx context.Context, input Input, now time.Time) (any, *Fault) {
	req, ok := input.Body.(UpdateResourceScheduleInput)
	if !ok {
		return nil, &Fault{Code: "INVALID_REQUEST", Message: "Solicitud inválida."}
	}
	if err := domain.ValidatePolicy(toDomainPolicy(req.Policy)); err != nil {
		return nil, &Fault{Code: "POLICY_VIOLATION", Message: err.Error()}
	}
	if invalidInterval, policyViolation := domain.ValidateScheduleRules(toDomainRules(req.WeeklySchedule)); invalidInterval || policyViolation {
		if invalidInterval {
			return nil, &Fault{Code: "INVALID_INTERVAL", Message: "Cada franja semanal debe tener apertura anterior al cierre."}
		}
		return nil, &Fault{Code: "POLICY_VIOLATION", Message: "Las franjas semanales no pueden solaparse en el mismo día."}
	}
	res, err := s.store.UpdateResourceSchedule(ctx, AuditContext{Actor: input.Principal, RequestID: input.RequestID}, input.ID, req, now)
	if err != nil {
		return nil, mapError(err)
	}
	return res, nil
}

func (s *Service) createResourceClosure(ctx context.Context, input Input, now time.Time) (any, *Fault) {
	req, ok := input.Body.(CreateResourceClosureInput)
	if !ok {
		return nil, &Fault{Code: "INVALID_REQUEST", Message: "Solicitud inválida."}
	}
	if !req.StartAt.Before(req.EndAt) {
		return nil, &Fault{Code: "INVALID_INTERVAL", Message: "El inicio del bloqueo debe ser anterior al término."}
	}
	closure, err := s.store.CreateResourceClosure(ctx, AuditContext{Actor: input.Principal, RequestID: input.RequestID}, input.ID, req, now)
	if err != nil {
		return nil, mapError(err)
	}
	return closure, nil
}

func (s *Service) createReservation(ctx context.Context, input Input, now time.Time) (any, *Fault) {
	req, ok := input.Body.(CreateReservationInput)
	if !ok {
		return nil, &Fault{Code: "INVALID_REQUEST", Message: "Solicitud inválida."}
	}
	if !req.StartAt.Before(req.EndAt) {
		return nil, &Fault{Code: "INVALID_INTERVAL", Message: "El inicio debe ser anterior al término."}
	}
	if !req.StartAt.After(now) {
		return nil, &Fault{Code: "INVALID_INTERVAL", Message: "La reserva debe comenzar en un instante futuro."}
	}
	req.IdempotencyKey = input.Idempotency
	req.RequestHash = hashCreateRequest(req.ResourceID, req.StartAt, req.EndAt)

	var confirmFn func(ctx context.Context, reservation demo.Reservation) error
	if s.notifier != nil {
		confirmation := input.Confirmation
		confirmation.Recipient = input.Principal.Email
		confirmFn = func(txCtx context.Context, reservation demo.Reservation) error {
			confirmation.StartAt = reservation.StartAt
			confirmation.EndAt = reservation.EndAt
			if err := s.notifier.Confirm(txCtx, confirmation); err != nil {
				slog.Error("notificaciones no confirmó el envío de reserva",
					"request_id", confirmation.RequestID,
					"reservation_id", reservation.ID,
					"tipo_error", fmt.Sprintf("%T", err),
				)
				return fmt.Errorf("%w: %v", ErrExternalConfirmation, err)
			}
			return nil
		}
	}

	res, err := s.store.CreateReservation(ctx, AuditContext{Actor: input.Principal, RequestID: input.RequestID}, req, now, confirmFn)
	if err != nil {
		return nil, mapError(err)
	}
	return res, nil
}

func (s *Service) updateReservation(ctx context.Context, input Input, now time.Time) (any, *Fault) {
	req, ok := input.Body.(UpdateReservationInput)
	if !ok {
		return nil, &Fault{Code: "INVALID_REQUEST", Message: "Solicitud inválida."}
	}
	res, err := s.store.UpdateReservation(ctx, AuditContext{Actor: input.Principal, RequestID: input.RequestID}, input.ID, req, now)
	if err != nil {
		return nil, mapError(err)
	}
	return res, nil
}

func (s *Service) cancelReservation(ctx context.Context, input Input, now time.Time) (any, *Fault) {
	req, ok := input.Body.(CancelReservationInput)
	if !ok {
		return nil, &Fault{Code: "INVALID_REQUEST", Message: "Solicitud inválida."}
	}
	res, err := s.store.CancelReservation(ctx, AuditContext{Actor: input.Principal, RequestID: input.RequestID}, input.ID, req, now)
	if err != nil {
		return nil, mapError(err)
	}
	return res, nil
}

func hashCreateRequest(resourceID string, startAt, endAt time.Time) string {
	payload, _ := json.Marshal(struct {
		ResourceID string `json:"resourceId"`
		StartAt    string `json:"startAt"`
		EndAt      string `json:"endAt"`
	}{
		ResourceID: resourceID,
		StartAt:    startAt.UTC().Format(time.RFC3339Nano),
		EndAt:      endAt.UTC().Format(time.RFC3339Nano),
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func toDomainPolicy(p demo.ResourcePolicy) domain.ResourcePolicy {
	return domain.ResourcePolicy{
		CancellationNoticeSeconds: p.CancellationNoticeSeconds,
		MinDurationSeconds:        p.MinDurationSeconds,
		MaxDurationSeconds:        p.MaxDurationSeconds,
		SlotDurationSeconds:       p.SlotDurationSeconds,
	}
}

func toDomainRules(rules []demo.WeeklyScheduleRule) []domain.WeeklyScheduleRule {
	out := make([]domain.WeeklyScheduleRule, 0, len(rules))
	for _, r := range rules {
		out = append(out, domain.WeeklyScheduleRule{
			DayOfWeek:      r.DayOfWeek,
			StartLocalTime: r.StartLocalTime,
			EndLocalTime:   r.EndLocalTime,
		})
	}
	return out
}

func mapError(err error) *Fault {
	switch {
	case errors.Is(err, ErrResourceNotFound):
		return &Fault{Code: "RESOURCE_NOT_FOUND", Message: "Recurso no encontrado."}
	case errors.Is(err, ErrReservationNotFound):
		return &Fault{Code: "RESERVATION_NOT_FOUND", Message: "Reserva no encontrada."}
	case errors.Is(err, ErrClosureNotFound):
		return &Fault{Code: "CLOSURE_NOT_FOUND", Message: "Bloqueo no encontrado."}
	case errors.Is(err, ErrResourceVersionConflict):
		return &Fault{Code: "RESOURCE_VERSION_CONFLICT", Message: "La versión del recurso cambió; consulta la versión actual antes de continuar."}
	case errors.Is(err, ErrResourceScheduleConflict):
		return &Fault{Code: "RESOURCE_SCHEDULE_CONFLICT", Message: "El cambio entra en conflicto con reservas confirmadas existentes."}
	case errors.Is(err, ErrResourceUnavailable):
		return &Fault{Code: "RESOURCE_UNAVAILABLE", Message: "El recurso no está disponible en ese intervalo."}
	case errors.Is(err, ErrReservationVersionConflict):
		return &Fault{Code: "RESERVATION_VERSION_CONFLICT", Message: "Consulta la versión actual antes de continuar."}
	case errors.Is(err, ErrReservationStateConflict):
		return &Fault{Code: "RESERVATION_STATE_CONFLICT", Message: "El estado de la reserva no permite esta operación."}
	case errors.Is(err, ErrIdempotencyConflict):
		return &Fault{Code: "IDEMPOTENCY_KEY_CONFLICT", Message: "La clave ya se utilizó con otra solicitud."}
	case errors.Is(err, ErrInvalidInterval):
		return &Fault{Code: "INVALID_INTERVAL", Message: "El intervalo solicitado no es válido."}
	case errors.Is(err, ErrAlreadyStarted):
		return &Fault{Code: "RESERVATION_ALREADY_STARTED", Message: "La reserva ya comenzó."}
	case errors.Is(err, ErrCancellationWindowClosed):
		return &Fault{Code: "CANCELLATION_WINDOW_CLOSED", Message: "El plazo para cancelar o reprogramar venció."}
	case errors.Is(err, ErrPolicyViolation):
		return &Fault{Code: "POLICY_VIOLATION", Message: "El intervalo no cumple la política del recurso."}
	case errors.Is(err, ErrExternalConfirmation):
		return &Fault{Code: "SERVICE_UNAVAILABLE", Message: "El servicio de notificaciones no pudo confirmar la operación."}
	case errors.Is(err, context.DeadlineExceeded):
		return &Fault{Code: "SERVICE_UNAVAILABLE", Message: "Tiempo de espera agotado al procesar la operación."}
	default:
		slog.Error("error interno en servicio", "tipo_error", fmt.Sprintf("%T", err))
		return &Fault{Code: "SERVICE_UNAVAILABLE", Message: "Servicio temporalmente no disponible."}
	}
}
