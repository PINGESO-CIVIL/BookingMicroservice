package e2e

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestRealBinaryEndToEnd(t *testing.T) {
	ctx := t.Context()

	// 1. Obtain real PostgreSQL (TEST_DATABASE_URL or Testcontainers PostgreSQL 17.11).
	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		testcontainers.SkipIfProviderIsNotHealthy(t)
		const image = "postgres:17.11@sha256:ff87138949ad9a46f32ff23bd6852b52ce024a13dffe9b4087be98292cdd3b4f"
		container, err := postgres.Run(ctx, image, postgres.BasicWaitStrategies())
		testcontainers.CleanupContainer(t, container)
		if err != nil {
			t.Fatal(err)
		}
		dsn, err = container.ConnectionString(ctx, "sslmode=disable")
		if err != nil {
			t.Fatal(err)
		}
	}

	// 2. Apply Goose migrations before starting the API binary (API never migrates on startup).
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpContext(ctx, db, "../db/migrations"); err != nil {
		t.Fatal(err)
	}

	// 3. Start local G10 Notificaciones HTTP server to verify coordinated confirmation & rollback.
	var failG10 atomic.Bool
	g10 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failG10.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"estado":"enviado"}`))
	}))
	defer g10.Close()

	// 4. Build and launch the real API binary on a free local port.
	binName := "bookingms-api"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	coverageDir := os.Getenv("BOOKING_E2E_COVERDIR")
	buildArgs := []string{"build", "-o", binPath}
	if coverageDir != "" {
		buildArgs = append(buildArgs, "-cover", "-covermode=atomic", "-coverpkg=./...")
	}
	buildArgs = append(buildArgs, "./cmd/api")
	buildCmd := exec.CommandContext(ctx, "go", buildArgs...)
	buildCmd.Dir = ".."
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("no se pudo compilar el binario real: %v\n%s", err, out)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	logPath := filepath.Join(t.TempDir(), "api.log")
	serverLogs, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer serverLogs.Close()
	procCtx, cancelProc := context.WithCancel(ctx)
	defer cancelProc()
	cmd := exec.CommandContext(procCtx, binPath)
	cmd.Stdout = serverLogs
	cmd.Stderr = serverLogs
	// This suite uses demo tokens. Override identity settings exported for the integrated stack.
	cmd.Env = append(os.Environ(),
		"API_ENV=dev",
		fmt.Sprintf("API_PORT=%d", port),
		"TZ=America/Santiago",
		"DATABASE_URL="+dsn,
		"FRONTEND_URL=http://127.0.0.1:5190",
		"AUTH_JWKS_URL=",
		"BOOKING_JWT_ISSUER=",
		"BOOKING_JWT_AUDIENCE=",
		"AUTH_COOKIE_NAME=",
		"NOTIFICACIONES_URL="+g10.URL,
		"NOTIFICACIONES_DEMO_DESTINATARIO=e2e@usach.cl",
	)
	if coverageDir != "" {
		cmd.Env = append(cmd.Env, "GOCOVERDIR="+coverageDir)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("no se pudo iniciar el binario real: %v", err)
	}
	defer func() {
		if coverageDir == "" {
			cancelProc()
			_ = cmd.Wait()
			return
		}
		// Go flushes binary coverage after main returns on graceful shutdown.
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Errorf("no se pudo detener el binario instrumentado: %v", err)
			cancelProc()
		}
		timer := time.AfterFunc(10*time.Second, cancelProc)
		defer timer.Stop()
		if err := cmd.Wait(); err != nil {
			t.Errorf("el binario instrumentado no cerró correctamente: %v", err)
		}
	}()

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: 5 * time.Second}

	readyCtx, cancelReady := context.WithTimeout(ctx, 20*time.Second)
	defer cancelReady()
	readyOK := false
	for readyCtx.Err() == nil {
		req, err := http.NewRequestWithContext(readyCtx, http.MethodGet, base+"/readyz", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				readyOK = true
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !readyOK {
		logs, err := os.ReadFile(logPath)
		t.Fatalf("el binario real no quedó listo en /readyz: %v\n%s", err, logs)
	}

	send := func(method, path, token, idemKey, body string) (int, string, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
		if err != nil {
			return 0, "", nil, err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("X-Request-Id", "e2e-"+uuid.NewString()[:8])
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, "", nil, err
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Content-Type"), data, err
	}
	call := func(method, path, token, idemKey, body string) (int, string, []byte) {
		t.Helper()
		status, contentType, data, err := send(method, path, token, idemKey, body)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return status, contentType, data
	}

	problemCode := func(data []byte) string {
		var p struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(data, &p)
		return p.Code
	}

	// Step A: Health & readiness.
	healthStatus, _, healthBody := call(http.MethodGet, "/healthz", "", "", "")
	readyStatus, _, _ := call(http.MethodGet, "/readyz", "", "", "")
	persistentMode := strings.Contains(string(healthBody), `"persistent":true`)

	// Step B: Role enforcement & resource creation on a guaranteed future day (+4 days).
	target := time.Now().UTC().Add(96 * time.Hour)
	weekday := int(target.Weekday())
	if weekday == 0 {
		weekday = 7
	}
	resPayload := fmt.Sprintf(`{
		"name":"Cancha E2E %s",
		"enabled":true,
		"timeZone":"America/Santiago",
		"policy":{"cancellationNoticeSeconds":3600,"minDurationSeconds":3600,"maxDurationSeconds":7200,"slotDurationSeconds":3600},
		"weeklySchedule":[{"dayOfWeek":%d,"startLocalTime":"10:00","endLocalTime":"18:00"}]
	}`, uuid.NewString()[:6], weekday)
	userCreateResStatus, userCreateResCT, userCreateResBody := call(http.MethodPost, "/api/v1/recursos", "demo-user", "", resPayload)
	adminCreateResStatus, _, adminCreateResBody := call(http.MethodPost, "/api/v1/recursos", "demo-admin", "", resPayload)
	var resource struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(adminCreateResBody, &resource); err != nil || resource.ID == "" {
		t.Fatalf("recurso no creado: %d %s", adminCreateResStatus, adminCreateResBody)
	}

	// Step C: Fetch real availability slots.
	from := target.Format("2006-01-02") + "T00:00:00Z"
	to := target.Add(48*time.Hour).Format("2006-01-02") + "T00:00:00Z"
	_, _, availBody := call(http.MethodGet, "/api/v1/recursos/"+resource.ID+"/disponibilidades?from="+from+"&to="+to, "demo-user", "", "")
	var avail struct {
		AvailableSlots []struct {
			StartAt string `json:"startAt"`
			EndAt   string `json:"endAt"`
		} `json:"availableSlots"`
	}
	if err := json.Unmarshal(availBody, &avail); err != nil || len(avail.AvailableSlots) < 3 {
		t.Fatalf("disponibilidad insuficiente: %s", availBody)
	}
	slot0, slot1, slot2 := avail.AvailableSlots[0], avail.AvailableSlots[1], avail.AvailableSlots[2]

	// Step D: G10 failure -> 503 RFC 9457 + complete DB rollback.
	failG10.Store(true)
	book0 := fmt.Sprintf(`{"resourceId":"%s","startAt":"%s","endAt":"%s"}`, resource.ID, slot0.StartAt, slot0.EndAt)
	idemKey := "e2e-idem-" + uuid.NewString()[:8]
	g10FailStatus, g10FailCT, g10FailBody := call(http.MethodPost, "/api/v1/reservas", "demo-user", idemKey, book0)
	listStatus, _, listAfterRollback := call(http.MethodGet, "/api/v1/reservas?resourceId="+resource.ID, "demo-user", "", "")
	var pageAfterRollback struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(listAfterRollback, &pageAfterRollback); listStatus != http.StatusOK || err != nil || pageAfterRollback.Items == nil {
		t.Fatalf("no se pudo verificar el rollback: HTTP %d, err=%v, body=%s", listStatus, err, listAfterRollback)
	}

	// Step E: G10 recovers -> retry with same Idempotency-Key succeeds, replay returns same ID, conflict returns 409.
	failG10.Store(false)
	createStatus, _, createBody := call(http.MethodPost, "/api/v1/reservas", "demo-user", idemKey, book0)
	var created struct {
		ID      string `json:"id"`
		Version int64  `json:"version"`
	}
	_ = json.Unmarshal(createBody, &created)
	replayStatus, _, replayBody := call(http.MethodPost, "/api/v1/reservas", "demo-user", idemKey, book0)
	var replayed struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(replayBody, &replayed)
	book1 := fmt.Sprintf(`{"resourceId":"%s","startAt":"%s","endAt":"%s"}`, resource.ID, slot1.StartAt, slot1.EndAt)
	idemConflictStatus, _, idemConflictBody := call(http.MethodPost, "/api/v1/reservas", "demo-user", idemKey, book1)

	// Step F: Concurrency — 5 concurrent bookings on slot1 -> exactly 1x 201 and 4x 409 RESOURCE_UNAVAILABLE.
	const workers = 5
	type bookingResult struct {
		status int
		body   []byte
		err    error
	}
	results := make(chan bookingResult, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			status, _, body, err := send(http.MethodPost, "/api/v1/reservas", "demo-user", "conc-"+uuid.NewString()[:8], book1)
			results <- bookingResult{status: status, body: body, err: err}
		})
	}
	wg.Wait()
	close(results)
	createdConc, conflictConc := 0, 0
	for result := range results {
		if result.err != nil {
			t.Errorf("reserva concurrente: %v", result.err)
			continue
		}
		switch {
		case result.status == http.StatusCreated:
			createdConc++
		case result.status == http.StatusConflict && problemCode(result.body) == "RESOURCE_UNAVAILABLE":
			conflictConc++
		default:
			t.Errorf("reserva concurrente: HTTP %d, body=%s", result.status, result.body)
		}
	}

	// Step G: REQ-012 administrative conflicts on occupied resource.
	disableStatus, _, disableBody := call(http.MethodPatch, "/api/v1/recursos/"+resource.ID, "demo-admin", "", `{"expectedVersion":1,"enabled":false}`)
	closureStatus, _, closureBody := call(http.MethodPost, "/api/v1/recursos/"+resource.ID+"/bloqueos", "demo-admin", "",
		fmt.Sprintf(`{"startAt":"%s","endAt":"%s","reason":"Mantención"}`, slot0.StartAt, slot0.EndAt))

	// Step H: Chained reservation operations (PATCH -> stale cancel 409 -> cancel 200 -> idempotent cancel 200 -> cross-user 404).
	patchStatus, _, patchBody := call(http.MethodPatch, "/api/v1/reservas/"+created.ID, "demo-user", "",
		fmt.Sprintf(`{"expectedVersion":1,"startAt":"%s","endAt":"%s"}`, slot2.StartAt, slot2.EndAt))
	var patched struct {
		Version int64 `json:"version"`
	}
	_ = json.Unmarshal(patchBody, &patched)
	staleCancelStatus, _, staleCancelBody := call(http.MethodPost, "/api/v1/reservas/"+created.ID+"/cancelaciones", "demo-user", "", `{"expectedVersion":1}`)
	cancelStatus, _, cancelBody := call(http.MethodPost, "/api/v1/reservas/"+created.ID+"/cancelaciones", "demo-user", "", `{"expectedVersion":2}`)
	var cancelled struct {
		Status  string `json:"status"`
		Version int64  `json:"version"`
	}
	_ = json.Unmarshal(cancelBody, &cancelled)
	cancelReplayStatus, _, cancelReplayBody := call(http.MethodPost, "/api/v1/reservas/"+created.ID+"/cancelaciones", "demo-user", "", `{"expectedVersion":1}`)
	var cancelReplayed struct {
		Version int64 `json:"version"`
	}
	_ = json.Unmarshal(cancelReplayBody, &cancelReplayed)
	crossUserStatus, _, crossUserBody := call(http.MethodGet, "/api/v1/reservas/"+created.ID, "demo-admin", "", "")

	report := fmt.Sprintf(`# Flujo E2E persistido sobre binario real

- Salud HTTP: %d (persistent=%t)
- PostgreSQL listo: %d
- Creación de recurso por usuario común: %d (%s, rfc9457=%t)
- Creación de recurso por admin: %d
- Fallo G10: %d (%s, rfc9457=%t, reservas tras rollback=%d)
- Creación tras recuperación G10: %d
- Replay idempotente: %d (mismo ID=%t)
- Conflicto de Idempotency-Key: %d (%s)
- Concurrencia (5 goroutines mismo bloque): creadas=%d, conflictos=%d
- Deshabilitar recurso con reservas confirmadas (REQ-012): %d (%s)
- Bloqueo sobre reserva confirmada (REQ-012): %d (%s)
- Reprogramación encadenada (PATCH): %d (version=%d)
- Cancelación con versión obsoleta: %d (%s)
- Cancelación con versión vigente: %d (status=%s, version=%d)
- Replay idempotente de cancelación: %d (version=%d)
- Aislamiento entre usuarios (reserva ajena): %d (%s)
`,
		healthStatus, persistentMode,
		readyStatus,
		userCreateResStatus, problemCode(userCreateResBody), strings.HasPrefix(userCreateResCT, "application/problem+json"),
		adminCreateResStatus,
		g10FailStatus, problemCode(g10FailBody), strings.HasPrefix(g10FailCT, "application/problem+json"), len(pageAfterRollback.Items),
		createStatus,
		replayStatus, created.ID != "" && created.ID == replayed.ID,
		idemConflictStatus, problemCode(idemConflictBody),
		createdConc, conflictConc,
		disableStatus, problemCode(disableBody),
		closureStatus, problemCode(closureBody),
		patchStatus, patched.Version,
		staleCancelStatus, problemCode(staleCancelBody),
		cancelStatus, cancelled.Status, cancelled.Version,
		cancelReplayStatus, cancelReplayed.Version,
		crossUserStatus, problemCode(crossUserBody),
	)

	expected, err := os.ReadFile("testdata/flujo-persistido.golden.md")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.ReplaceAll(string(expected), "\r\n", "\n")
	if report != want {
		t.Fatalf("reporte E2E difiere del golden:\n--- OBTENIDO ---\n%s\n--- ESPERADO ---\n%s", report, want)
	}
}
