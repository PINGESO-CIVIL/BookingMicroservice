package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"bookingms/internal/service"
	"bookingms/internal/service/demo"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

type handler struct {
	service        *service.Service
	sequence       atomic.Uint64
	authorize      Authorizer
	frontendOrigin string
	cookieName     string
}

type operation struct {
	name              service.Operation
	admin             bool
	request           func() any
	required, allowed string
	minFields         int
}

// New connects the HTTP routes to the application service.
func New(svc *service.Service) http.Handler {
	return NewWithAuthorizer(svc, nil, "", "")
}

func NewWithAuthorizer(svc *service.Service, authorize Authorizer, frontendOrigin, cookieName string) http.Handler {
	s := &handler{service: svc, authorize: authorize, frontendOrigin: frontendOrigin, cookieName: cookieName}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		s.reply(w, 200, HealthResponse{Status: "ok", Mode: "persistent", Persistent: true})
	})
	registerRoutes(newHuma(mux), s)
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ready := svc.Ready(r.Context())
		status := http.StatusOK
		if !ready {
			status = http.StatusServiceUnavailable
		}
		s.reply(w, status, struct {
			Ready bool `json:"ready"`
		}{Ready: ready})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, 404, "RESOURCE_NOT_FOUND", "Ruta no encontrada.")
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		origin := r.Header.Get("Origin")
		w.Header().Add("Vary", "Origin")
		if origin != "" && origin == frontendOrigin {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key, X-Mock-Scenario, X-Mock-Role, X-Request-Id")
			w.Header().Set("Access-Control-Expose-Headers", "X-Request-Id")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(204)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *handler) requestID(r *http.Request) string {
	if r != nil {
		if id := strings.TrimSpace(r.Header.Get("X-Request-Id")); id != "" {
			return id
		}
	}
	return fmt.Sprintf("request-%06d", s.sequence.Add(1))
}

func (s *handler) reply(w http.ResponseWriter, status int, body any) {
	if status == 204 {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (s *handler) replyProblem(w http.ResponseWriter, problem ErrorResponse) {
	w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
	w.WriteHeader(problem.Status)
	_ = json.NewEncoder(w).Encode(problem)
}

func (s *handler) fail(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	instance := ""
	if r != nil && r.URL != nil {
		instance = r.URL.Path
	}
	s.replyProblem(w, ErrorResponse{
		Type:      "about:blank",
		Title:     problemTitle(status),
		Status:    status,
		Detail:    message,
		Instance:  instance,
		Code:      code,
		RequestID: s.requestID(r),
	})
}

type transportError struct {
	ErrorResponse
}

func (e *transportError) Error() string             { return e.Detail }
func (e *transportError) GetStatus() int            { return e.Status }
func (e *transportError) ContentType(string) string { return "application/problem+json; charset=utf-8" }

func (s *handler) fault(reqID, instance string, fault *service.Fault) *transportError {
	code := fault.Code
	if code == "" {
		code = "INVALID_REQUEST"
	}
	message := fault.Message
	if message == "" {
		message = "No se pudo procesar la solicitud."
	}
	if reqID == "" {
		reqID = fmt.Sprintf("request-%06d", s.sequence.Add(1))
	}
	status := httpStatusForCode(code)
	return &transportError{
		ErrorResponse: ErrorResponse{
			Type:      "about:blank",
			Title:     problemTitle(status),
			Status:    status,
			Detail:    message,
			Instance:  instance,
			Code:      code,
			RequestID: reqID,
			Details:   fault.Details,
		},
	}
}

func problemTitle(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "Solicitud inválida"
	case http.StatusUnauthorized:
		return "No autenticado"
	case http.StatusForbidden:
		return "Operación prohibida"
	case http.StatusNotFound:
		return "Recurso no encontrado"
	case http.StatusConflict:
		return "Conflicto de estado o concurrencia"
	case http.StatusUnprocessableEntity:
		return "Regla de negocio incumplida"
	case http.StatusServiceUnavailable:
		return "Servicio no disponible"
	default:
		return "Error interno del servidor"
	}
}

func httpStatusForCode(code string) int {
	switch code {
	case "UNAUTHENTICATED":
		return http.StatusUnauthorized
	case "FORBIDDEN":
		return http.StatusForbidden
	case "RESERVATION_NOT_FOUND", "RESOURCE_NOT_FOUND", "CLOSURE_NOT_FOUND":
		return http.StatusNotFound
	case "RESERVATION_VERSION_CONFLICT", "RESOURCE_VERSION_CONFLICT", "RESOURCE_SCHEDULE_CONFLICT",
		"RESOURCE_UNAVAILABLE", "RESERVATION_STATE_CONFLICT", "IDEMPOTENCY_KEY_CONFLICT":
		return http.StatusConflict
	case "INVALID_INTERVAL", "RESERVATION_ALREADY_STARTED", "CANCELLATION_WINDOW_CLOSED",
		"POLICY_VIOLATION", "ATTRIBUTES_INVALID":
		return http.StatusUnprocessableEntity
	case "SERVICE_UNAVAILABLE":
		return http.StatusServiceUnavailable
	case "INTERNAL_ERROR":
		return http.StatusInternalServerError
	default:
		return http.StatusBadRequest
	}
}

type validatedInputKey struct{}
type requestIDKey struct{}
type requestPathKey struct{}

// validate preserves the existing authorization order and strict JSON decoding
// before Huma invokes the registered handler.
func (s *handler) validate(op operation, ctx huma.Context, next func(huma.Context)) {
	r, w := humago.Unwrap(ctx)
	reqID := s.requestID(r)
	instance := r.URL.Path
	authorization := r.Header.Get("Authorization")
	var principal service.Principal
	if s.authorize != nil {
		if cookie, err := r.Cookie(s.cookieName); err == nil {
			if r.Method != http.MethodGet && r.Header.Get("Origin") != s.frontendOrigin {
				response := s.fault(reqID, instance, &service.Fault{Code: "FORBIDDEN", Message: "Operación no autorizada."})
				s.replyProblem(w, response.ErrorResponse)
				return
			}
			authorization = "Bearer " + cookie.Value
		}
		authenticated, fault := s.authorize(authorization, operationPermission(op))
		if fault != nil {
			response := s.fault(reqID, instance, fault)
			s.replyProblem(w, response.ErrorResponse)
			return
		}
		principal = authenticated
		if op.admin {
			principal.IsAdmin = true
		}
	} else {
		if authorization == "" {
			switch r.Header.Get("X-Mock-Role") {
			case "user":
				authorization = "Bearer demo-user"
			case "admin":
				authorization = "Bearer demo-admin"
			}
		}
		switch authorization {
		case "Bearer demo-user":
			principal = service.Principal{Issuer: "demo", Subject: "user-001", IsAdmin: false}
		case "Bearer demo-admin":
			principal = service.Principal{Issuer: "demo", Subject: "admin-001", IsAdmin: true}
		}
	}
	if fault := s.service.Authorize(op.admin, principal); fault != nil {
		response := s.fault(reqID, instance, fault)
		s.replyProblem(w, response.ErrorResponse)
		return
	}
	if r.Method == http.MethodGet && r.Body != nil && r.ContentLength > 0 {
		s.fail(w, r, 400, "INVALID_REQUEST", "Las consultas no reciben cuerpo.")
		return
	}
	query, queryErr := url.ParseQuery(r.URL.RawQuery)
	allowsQuery := op.name == "listReservations" || op.name == "listAdminReservations" ||
		op.name == "listResources" || op.name == "getResourceAvailability"
	if queryErr != nil || (!allowsQuery && r.URL.RawQuery != "") {
		s.fail(w, r, 400, "INVALID_REQUEST", "Parámetro no admitido.")
		return
	}

	var bodyInput any
	var confirmation service.Confirmation
	if op.request != nil {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			s.fail(w, r, 400, "INVALID_REQUEST", "Se requiere un cuerpo JSON.")
			return
		}
		body := http.MaxBytesReader(w, r.Body, 1<<20)
		target := op.request()
		if err := DecodeRequest(body, target, op.required, op.allowed, op.minFields); err != nil {
			s.fail(w, r, 400, "INVALID_REQUEST", "La solicitud contiene campos ausentes, no admitidos o con formato incorrecto.")
			return
		}
		normalized, err := json.Marshal(target)
		if err != nil {
			s.fail(w, r, 500, "INTERNAL_ERROR", "No se pudo preparar la solicitud JSON.")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(normalized))

		var convErr error
		bodyInput, convErr = toServiceBody(target)
		if convErr != nil {
			s.fail(w, r, 400, "INVALID_REQUEST", "La solicitud contiene valores con formato incorrecto.")
			return
		}
		if create, ok := target.(*CreateReservationRequest); ok {
			confirmation.StartAt, confirmation.EndAt = create.StartAt, create.EndAt
		}
	}

	var idempotency string
	if op.name == "createReservation" {
		key := r.Header.Get("Idempotency-Key")
		if !ValidText(key, 128) {
			s.fail(w, r, 400, "INVALID_REQUEST", "Idempotency-Key debe tener entre 1 y 128 caracteres.")
			return
		}
		idempotency = key
		confirmation.Authorization = authorization
		confirmation.RequestID = reqID
		confirmation.IdempotencyKey = notificationKey(principal, key)
	}

	id := r.PathValue("id")
	closureID := r.PathValue("closureId")
	if (id != "" && !ValidUUID(id)) || (closureID != "" && !ValidUUID(closureID)) {
		s.fail(w, r, 400, "INVALID_REQUEST", "El identificador debe ser un UUID.")
		return
	}
	id = strings.ToLower(id)
	input := service.Input{
		ID:           id,
		ClosureID:    strings.ToLower(closureID),
		Principal:    principal,
		RequestID:    reqID,
		Body:         bodyInput,
		Confirmation: confirmation,
		Idempotency:  idempotency,
	}
	switch op.name {
	case "listReservations", "listAdminReservations", "listResources":
		var message string
		input.Query, message = listQuery(query, op.name)
		if message != "" {
			s.fail(w, r, http.StatusBadRequest, "INVALID_REQUEST", message)
			return
		}
		query.Del("cursor")
		input.Query.CursorScope = r.URL.Path + "|" + principal.Issuer + "|" + principal.Subject + "|" + query.Encode()
	case "getResourceAvailability":
		if !queryAllowed(query, "from to") {
			s.fail(w, r, http.StatusBadRequest, "INVALID_REQUEST", "Parámetro no admitido.")
			return
		}
		from, to, err := rangeQuery(query, true)
		if err != nil {
			s.fail(w, r, http.StatusBadRequest, "INVALID_REQUEST", "Consulta un rango válido de hasta 31 días.")
			return
		}
		input.Query.From, input.Query.To = from, to
	}
	ctx = huma.WithValue(ctx, validatedInputKey{}, input)
	ctx = huma.WithValue(ctx, requestIDKey{}, reqID)
	ctx = huma.WithValue(ctx, requestPathKey{}, instance)
	next(ctx)
}

func toServiceBody(target any) (any, error) {
	switch req := target.(type) {
	case *CreateReservationRequest:
		startAt, err := time.Parse(time.RFC3339Nano, req.StartAt)
		if err != nil {
			return nil, err
		}
		endAt, err := time.Parse(time.RFC3339Nano, req.EndAt)
		if err != nil {
			return nil, err
		}
		return service.CreateReservationInput{
			ResourceID: strings.ToLower(req.ResourceID),
			StartAt:    startAt.UTC(),
			EndAt:      endAt.UTC(),
		}, nil
	case *UpdateReservationRequest:
		out := service.UpdateReservationInput{
			ExpectedVersion: req.ExpectedVersion,
			ReplaceAttrs:    req.Attributes != nil,
		}
		if req.ResourceID != nil {
			lower := strings.ToLower(*req.ResourceID)
			out.ResourceID = &lower
		}
		if req.StartAt != nil {
			t, err := time.Parse(time.RFC3339Nano, *req.StartAt)
			if err != nil {
				return nil, err
			}
			u := t.UTC()
			out.StartAt = &u
		}
		if req.EndAt != nil {
			t, err := time.Parse(time.RFC3339Nano, *req.EndAt)
			if err != nil {
				return nil, err
			}
			u := t.UTC()
			out.EndAt = &u
		}
		return out, nil
	case *CancelReservationRequest:
		return service.CancelReservationInput{ExpectedVersion: req.ExpectedVersion}, nil
	case *CreateResourceRequest:
		var schedule []demo.WeeklyScheduleRule
		if req.WeeklySchedule != nil {
			schedule = *req.WeeklySchedule
		}
		return service.CreateResourceInput{
			Name:              req.Name,
			Enabled:           req.Enabled,
			TimeZone:          req.TimeZone,
			Policy:            req.Policy,
			ExternalReference: req.ExternalReference,
			WeeklySchedule:    schedule,
		}, nil
	case *UpdateResourceRequest:
		return service.UpdateResourceInput{
			ExpectedVersion:   req.ExpectedVersion,
			Name:              req.Name,
			Enabled:           req.Enabled,
			TimeZone:          req.TimeZone,
			Policy:            req.Policy,
			ExternalReference: req.ExternalReference,
		}, nil
	case *UpdateResourceScheduleRequest:
		return service.UpdateResourceScheduleInput{
			ExpectedVersion: req.ExpectedVersion,
			Policy:          req.Policy,
			WeeklySchedule:  req.WeeklySchedule,
		}, nil
	case *CreateResourceClosureRequest:
		startAt, err := time.Parse(time.RFC3339Nano, req.StartAt)
		if err != nil {
			return nil, err
		}
		endAt, err := time.Parse(time.RFC3339Nano, req.EndAt)
		if err != nil {
			return nil, err
		}
		return service.CreateResourceClosureInput{
			StartAt: startAt.UTC(),
			EndAt:   endAt.UTC(),
			Reason:  req.Reason,
		}, nil
	default:
		return nil, fmt.Errorf("unsupported request body %T", target)
	}
}

func includes(list, value string) bool {
	for _, item := range strings.Fields(list) {
		if item == value {
			return true
		}
	}
	return false
}

func queryAllowed(q url.Values, allowed string) bool {
	for key, values := range q {
		if !includes(allowed, key) || len(values) != 1 {
			return false
		}
	}
	return true
}

func rangeQuery(q url.Values, required bool) (time.Time, time.Time, error) {
	if !required && !q.Has("from") && !q.Has("to") {
		return time.Time{}, time.Time{}, nil
	}
	from, err := time.Parse(time.RFC3339Nano, q.Get("from"))
	if err != nil {
		return from, from, err
	}
	to, err := time.Parse(time.RFC3339Nano, q.Get("to"))
	if err != nil || !from.Before(to) {
		return from, to, fmt.Errorf("invalid range")
	}
	return from, to, nil
}

func listQuery(q url.Values, operation service.Operation) (service.Query, string) {
	allowed := "enabled limit cursor"
	isResourceList := operation == "listResources"
	if !isResourceList {
		allowed = "resourceId status from to limit cursor"
	}
	if !queryAllowed(q, allowed) {
		return service.Query{}, "Filtro no admitido."
	}
	from, to, err := rangeQuery(q, false)
	if err != nil {
		return service.Query{}, "Completa ambos extremos de un rango válido."
	}
	enabled := true
	if value, ok := q["enabled"]; ok {
		if value[0] != "true" && value[0] != "false" {
			return service.Query{}, "enabled debe ser true o false."
		}
		enabled = value[0] == "true"
	}
	if status := q.Get("status"); q.Has("status") && status != "confirmed" && status != "cancelled" {
		return service.Query{}, "Estado inválido."
	}
	resourceID := strings.ToLower(q.Get("resourceId"))
	if q.Has("resourceId") && !ValidUUID(resourceID) {
		return service.Query{}, "resourceId debe ser un UUID."
	}
	if q.Has("cursor") && !ValidText(q.Get("cursor"), 2048) {
		return service.Query{}, "Cursor inválido."
	}
	limit := 20
	if value, ok := q["limit"]; ok {
		limit, err = strconv.Atoi(value[0])
		if err != nil || limit < 1 || limit > 100 {
			return service.Query{}, "limit debe estar entre 1 y 100."
		}
	}
	return service.Query{
		Enabled: enabled, Status: q.Get("status"), ResourceID: resourceID,
		From: from, To: to, Limit: limit, Cursor: q.Get("cursor"),
	}, ""
}

// G10 accepts UUID keys. Scope the derived key to the authenticated principal and write.
func notificationKey(principal service.Principal, key string) [16]byte {
	digest := sha256.Sum256([]byte(fmt.Sprintf("bookingms:confirmacion:v1:%q:%q:%s", principal.Issuer, principal.Subject, key)))
	var id [16]byte
	copy(id[:], digest[:16])
	id[6] = (id[6] & 0x0f) | 0x80
	id[8] = (id[8] & 0x3f) | 0x80
	return id
}
