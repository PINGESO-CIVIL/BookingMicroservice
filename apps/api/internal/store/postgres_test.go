package store_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"bookingms/internal/api"
	"bookingms/internal/repository"
	"bookingms/internal/service"
	"bookingms/internal/service/demo"
	"bookingms/internal/store"
	"bookingms/internal/store/notificaciones"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestPostgresReadinessAfterMigrations(t *testing.T) {
	testcontainers.SkipIfProviderIsNotHealthy(t)
	const image = "postgres:17.11@sha256:ff87138949ad9a46f32ff23bd6852b52ce024a13dffe9b4087be98292cdd3b4f"
	ctx := t.Context()
	container, err := postgres.Run(ctx, image, postgres.BasicWaitStrategies())
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	pg, err := store.OpenPostgres(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	if pg.Ready(ctx) {
		t.Fatal("la base recién creada todavía no tiene el esquema de Agenda")
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpContext(ctx, db, "../../db/migrations"); err != nil {
		t.Fatal(err)
	}
	if !pg.Ready(ctx) {
		t.Fatal("la base migrada debe estar disponible")
	}

	t.Run("listado HTTP desde PostgreSQL", func(t *testing.T) {
		testResourceCatalog(t, db, pg)
	})
	t.Run("flujo completo, concurrencia, idempotencia, auditoría y confirmación G10", func(t *testing.T) {
		testFullPersistedFlow(t, db, pg)
	})
}

func testResourceCatalog(t *testing.T, db *sql.DB, pg *store.Postgres) {
	t.Helper()
	svc := service.New(pg)
	handler := api.NewWithAuthorizer(svc, func(authorization, permission string) (service.Principal, *service.Fault) {
		if authorization == "" {
			return service.Principal{}, &service.Fault{Code: "UNAUTHENTICATED", Message: "Se requiere autenticación."}
		}
		if authorization == "Bearer sin-permiso" || permission != "recursos:leer" {
			return service.Principal{}, &service.Fault{Code: "FORBIDDEN", Message: "Operación no autorizada."}
		}
		return service.Principal{Issuer: "test", Subject: strings.TrimPrefix(authorization, "Bearer ")}, nil
	}, "", "")
	get := func(user, query string, status int) demo.Page[demo.Resource] {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/api/v1/recursos?"+query, nil)
		if user != "" {
			request.Header.Set("Authorization", "Bearer "+user)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("HTTP %d, se esperaba %d: %s", response.Code, status, response.Body)
		}
		var page demo.Page[demo.Resource]
		if status == http.StatusOK {
			if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
		}
		return page
	}
	if empty := get("ana", "", 200); empty.Items == nil || len(empty.Items) != 0 || empty.NextCursor != nil {
		t.Fatalf("catálogo vacío inesperado: %+v", empty)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO bookingms.resources (
		id, name, enabled, time_zone, cancellation_notice_seconds, min_duration_seconds, max_duration_seconds, slot_duration_seconds
	) VALUES
		('00000000-0000-4000-8000-000000000003', 'Tercero', true, 'America/Santiago', 7200, 3600, 7200, 3600),
		('00000000-0000-4000-8000-000000000001', 'Primero', true, 'America/Santiago', 7200, 3600, 7200, 3600),
		('00000000-0000-4000-8000-000000000002', 'Deshabilitado', false, 'America/Santiago', 7200, 3600, 7200, 3600)`); err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"ana", "luis"} {
		first := get(user, "limit=1", 200)
		if first.NextCursor == nil || len(first.Items) != 1 {
			t.Fatalf("primera página inesperada: %+v", first)
		}
		second := get(user, "limit=1&cursor="+url.QueryEscape(*first.NextCursor), 200)
		if len(second.Items) != 1 || second.NextCursor != nil || !slices.Equal(
			[]string{first.Items[0].Name, second.Items[0].Name}, []string{"Primero", "Tercero"}) {
			t.Fatalf("paginación inesperada: %+v, %+v", first, second)
		}
		disabled := get(user, "enabled=false", 200)
		if len(disabled.Items) != 1 || disabled.Items[0].Name != "Deshabilitado" || disabled.Items[0].Enabled {
			t.Fatalf("filtro inesperado: %+v", disabled)
		}
	}
	get("", "", 401)
	get("sin-permiso", "", 403)
}

func testFullPersistedFlow(t *testing.T, db *sql.DB, pg *store.Postgres) {
	t.Helper()

	var failG10 atomic.Bool
	var g10Calls atomic.Int32
	g10 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g10Calls.Add(1)
		if failG10.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"estado":"enviado"}`))
	}))
	defer g10.Close()

	sender, err := notificaciones.NewSender(g10.URL, "usuario@usach.cl")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	svc := service.New(pg)
	svc.SetClock(func() time.Time { return now })
	svc.SetNotifier(sender)
	handler := api.New(svc)

	doReq := func(method, path, token, idemKey, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Request-Id", "it-req-1")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. Admin creates a resource with Tuesday (dayOfWeek=2) 18:00-22:00 America/Santiago (21:00Z-01:00Z).
	createResBody := `{
		"name":"Cancha Central",
		"enabled":true,
		"timeZone":"America/Santiago",
		"policy":{"cancellationNoticeSeconds":7200,"minDurationSeconds":3600,"maxDurationSeconds":7200,"slotDurationSeconds":3600},
		"weeklySchedule":[{"dayOfWeek":2,"startLocalTime":"18:00","endLocalTime":"22:00"}]
	}`
	rec := doReq("POST", "/api/v1/recursos", "demo-admin", "", createResBody)
	if rec.Code != 201 {
		t.Fatalf("createResource = %d: %s", rec.Code, rec.Body)
	}
	var resource demo.ResourceDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &resource); err != nil {
		t.Fatal(err)
	}

	// 2. When G10 fails, POST /api/v1/reservas returns 503 and rolls back completely.
	failG10.Store(true)
	bookBody := `{"resourceId":"` + resource.ID + `","startAt":"2026-11-10T21:00:00Z","endAt":"2026-11-10T22:00:00Z"}`
	rec = doReq("POST", "/api/v1/reservas", "demo-user", "idem-001", bookBody)
	if rec.Code != 503 {
		t.Fatalf("expected 503 when G10 fails, got %d: %s", rec.Code, rec.Body)
	}
	listRec := doReq("GET", "/api/v1/reservas", "demo-user", "", "")
	var emptyPage demo.Page[demo.Reservation]
	_ = json.Unmarshal(listRec.Body.Bytes(), &emptyPage)
	if len(emptyPage.Items) != 0 {
		t.Fatalf("expected 0 reservations after G10 rollback, got %d", len(emptyPage.Items))
	}

	// 3. G10 recovers -> retry with same Idempotency-Key succeeds (201) and persists.
	failG10.Store(false)
	rec = doReq("POST", "/api/v1/reservas", "demo-user", "idem-001", bookBody)
	if rec.Code != 201 {
		t.Fatalf("createReservation retry = %d: %s", rec.Code, rec.Body)
	}
	var created demo.Reservation
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	callsAfterCreate := g10Calls.Load()

	// 4. Idempotent replay returns same reservation without calling G10 again.
	replay := doReq("POST", "/api/v1/reservas", "demo-user", "idem-001", bookBody)
	if replay.Code != 201 || !bytes.Contains(replay.Body.Bytes(), []byte(created.ID)) {
		t.Fatalf("idempotent replay failed: %d %s", replay.Code, replay.Body)
	}
	if g10Calls.Load() != callsAfterCreate {
		t.Fatal("idempotent replay must not re-invoke G10")
	}

	// 5. Same Idempotency-Key with different payload -> 409 IDEMPOTENCY_KEY_CONFLICT.
	otherSlot := `{"resourceId":"` + resource.ID + `","startAt":"2026-11-10T22:00:00Z","endAt":"2026-11-10T23:00:00Z"}`
	conflict := doReq("POST", "/api/v1/reservas", "demo-user", "idem-001", otherSlot)
	if conflict.Code != 409 || !strings.Contains(conflict.Body.String(), "IDEMPOTENCY_KEY_CONFLICT") {
		t.Fatalf("expected 409 IDEMPOTENCY_KEY_CONFLICT, got %d %s", conflict.Code, conflict.Body)
	}

	// 6. Concurrent double-booking of 22:00Z-23:00Z -> exactly one 201 and one 409 RESOURCE_UNAVAILABLE.
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			key := "concurrent-key-" + string(rune('a'+idx))
			r := doReq("POST", "/api/v1/reservas", "demo-user", key, otherSlot)
			codes[idx] = r.Code
		}(i)
	}
	wg.Wait()
	slices.Sort(codes)
	if !slices.Equal(codes, []int{201, 409}) {
		t.Fatalf("expected [201 409] under concurrency, got %v", codes)
	}

	// 7. REQ-012: disabling resource with confirmed future reservations -> 409 RESOURCE_SCHEDULE_CONFLICT.
	disableRec := doReq("PATCH", "/api/v1/recursos/"+resource.ID, "demo-admin", "", `{"expectedVersion":1,"enabled":false}`)
	if disableRec.Code != 409 || !strings.Contains(disableRec.Body.String(), "RESOURCE_SCHEDULE_CONFLICT") {
		t.Fatalf("expected 409 RESOURCE_SCHEDULE_CONFLICT on disable, got %d %s", disableRec.Code, disableRec.Body)
	}

	// 8. REQ-012: closure overlapping confirmed reservation -> 409 RESOURCE_SCHEDULE_CONFLICT.
	closureRec := doReq("POST", "/api/v1/recursos/"+resource.ID+"/bloqueos", "demo-admin", "",
		`{"startAt":"2026-11-10T21:30:00Z","endAt":"2026-11-10T22:30:00Z","reason":"Mantención"}`)
	if closureRec.Code != 409 || !strings.Contains(closureRec.Body.String(), "RESOURCE_SCHEDULE_CONFLICT") {
		t.Fatalf("expected 409 RESOURCE_SCHEDULE_CONFLICT on closure, got %d %s", closureRec.Code, closureRec.Body)
	}

	// 9. Cross-user isolation: demo-admin calling personal GET /api/v1/reservas/{id} for demo-user's reservation -> 404.
	hidden := doReq("GET", "/api/v1/reservas/"+created.ID, "demo-admin", "", "")
	if hidden.Code != 404 {
		t.Fatalf("expected 404 for another user's reservation, got %d %s", hidden.Code, hidden.Body)
	}

	// 10. Cancel reservation + idempotent replay with stale version -> both 200 cancelled.
	now = now.Add(time.Minute)
	cancel1 := doReq("POST", "/api/v1/reservas/"+created.ID+"/cancelaciones", "demo-user", "", `{"expectedVersion":1}`)
	if cancel1.Code != 200 || !strings.Contains(cancel1.Body.String(), `"status":"cancelled"`) {
		t.Fatalf("cancel1 = %d %s", cancel1.Code, cancel1.Body)
	}
	cancel2 := doReq("POST", "/api/v1/reservas/"+created.ID+"/cancelaciones", "demo-user", "", `{"expectedVersion":1}`)
	if cancel2.Code != 200 || !strings.Contains(cancel2.Body.String(), `"version":2`) {
		t.Fatalf("idempotent cancel2 = %d %s", cancel2.Code, cancel2.Body)
	}

	// 11. Resource closure create + delete -> verify audit_log entries.
	now = now.Add(time.Minute)
	validClosure := doReq("POST", "/api/v1/recursos/"+resource.ID+"/bloqueos", "demo-admin", "",
		`{"startAt":"2026-11-12T15:00:00Z","endAt":"2026-11-12T16:00:00Z","reason":"Inspección"}`)
	if validClosure.Code != 201 {
		t.Fatalf("createClosure = %d %s", validClosure.Code, validClosure.Body)
	}
	var closure demo.ResourceClosure
	if err := json.Unmarshal(validClosure.Body.Bytes(), &closure); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	delClosure := doReq("DELETE", "/api/v1/recursos/"+resource.ID+"/bloqueos/"+closure.ID, "demo-admin", "", "")
	if delClosure.Code != 204 {
		t.Fatalf("deleteClosure = %d %s", delClosure.Code, delClosure.Body)
	}

	// Verify audit_log for reservation: exactly 2 rows (created + cancelled; no duplicates from replays or rollbacks).
	q := repository.New(db)
	resAudit, err := q.ListAuditLogsByEntity(t.Context(), repository.ListAuditLogsByEntityParams{
		EntityType: "reservation",
		EntityID:   uuid.MustParse(created.ID),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resAudit) != 2 || resAudit[0].Action != "reservation.created" || resAudit[1].Action != "reservation.cancelled" {
		t.Fatalf("auditoría de reserva inesperada: %+v", resAudit)
	}
	for _, entry := range resAudit {
		if entry.ActorIssuer != "demo" || entry.ActorSubject != "user-001" || !entry.RequestID.Valid || entry.RequestID.String != "it-req-1" || entry.OccurredAt.IsZero() {
			t.Fatalf("metadatos de auditoría incompletos: %+v", entry)
		}
	}

	// Verify audit_log for resource: 1 row (created; failed disable did not write an audit row).
	resourceAudit, err := q.ListAuditLogsByEntity(t.Context(), repository.ListAuditLogsByEntityParams{
		EntityType: "resource",
		EntityID:   uuid.MustParse(resource.ID),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resourceAudit) != 1 || resourceAudit[0].Action != "resource.created" || resourceAudit[0].ActorSubject != "admin-001" {
		t.Fatalf("auditoría de recurso inesperada: %+v", resourceAudit)
	}

	// Verify audit_log for closure: 2 rows (created + deleted).
	closureAudit, err := q.ListAuditLogsByEntity(t.Context(), repository.ListAuditLogsByEntityParams{
		EntityType: "resource_closure",
		EntityID:   uuid.MustParse(closure.ID),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(closureAudit) != 2 || closureAudit[0].Action != "resource_closure.created" || closureAudit[1].Action != "resource_closure.deleted" {
		t.Fatalf("auditoría de bloqueo inesperada: %+v", closureAudit)
	}
}
