package e2e

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

type e2eEnv struct {
	t        *testing.T
	base     string
	binPath  string
	client   *http.Client
	g10URL   string
	g10Mode  *atomic.Int32
	lastRecp *atomic.Value
	stop     func()
}

func setupE2EDB(t *testing.T) string {
	t.Helper()
	ctx := t.Context()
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
	return dsn
}

func buildRealBinary(t *testing.T) string {
	t.Helper()
	binName := "bookingms-api"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	buildArgs := []string{"build", "-o", binPath}
	if os.Getenv("BOOKING_E2E_COVERDIR") != "" {
		buildArgs = append(buildArgs, "-cover", "-covermode=atomic", "-coverpkg=./...")
	}
	buildArgs = append(buildArgs, "./cmd/api")
	cmd := exec.CommandContext(t.Context(), "go", buildArgs...)
	cmd.Dir = ".."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("no se pudo compilar el binario real: %v\n%s", err, out)
	}
	return binPath
}

func startRealServer(t *testing.T, dsn, binPath string, extraEnv []string, preferPort8080 bool) *e2eEnv {
	t.Helper()

	var g10Mode atomic.Int32
	var lastRecp atomic.Value
	lastRecp.Store("")
	g10 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Destinatario string `json:"destinatario"`
		}
		if json.Unmarshal(body, &payload) == nil {
			lastRecp.Store(payload.Destinatario)
		}
		switch g10Mode.Load() {
		case 1:
			w.WriteHeader(http.StatusInternalServerError)
		case 2:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"estado":"fallido"}`))
		case 3:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{invalid-json`))
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"estado":"enviado"}`))
		}
	}))
	t.Cleanup(g10.Close)

	port := 0
	if preferPort8080 {
		if ln, err := net.Listen("tcp", "127.0.0.1:8080"); err == nil {
			port = 8080
			_ = ln.Close()
		}
	}
	if port == 0 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port = ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()
	}

	docsDir := t.TempDir()
	if spec, err := os.ReadFile("../../../contracts/openapi.yaml"); err == nil {
		_ = os.WriteFile(filepath.Join(docsDir, "openapi.yaml"), spec, 0o600)
	}

	logPath := filepath.Join(t.TempDir(), "api.log")
	serverLogs, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverLogs.Close() })

	procCtx, cancelProc := context.WithCancel(context.Background())
	cmd := exec.CommandContext(procCtx, binPath)
	cmd.Stdout = serverLogs
	cmd.Stderr = serverLogs
	env := append(os.Environ(),
		"API_ENV=dev",
		fmt.Sprintf("API_PORT=%d", port),
		"TZ=America/Santiago",
		"DATABASE_URL="+dsn,
		"FRONTEND_URL=http://127.0.0.1:5190",
		"API_DOCS_DIR="+docsDir,
		"NOTIFICACIONES_URL="+g10.URL,
	)
	env = append(env, extraEnv...)
	if covDir := os.Getenv("BOOKING_E2E_COVERDIR"); covDir != "" {
		env = append(env, "GOCOVERDIR="+covDir)
	}
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		t.Fatalf("no se pudo iniciar el binario real: %v", err)
	}

	stop := func() {
		if os.Getenv("BOOKING_E2E_COVERDIR") == "" {
			cancelProc()
			_ = cmd.Wait()
			return
		}
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			cancelProc()
		}
		timer := time.AfterFunc(10*time.Second, cancelProc)
		defer timer.Stop()
		_ = cmd.Wait()
	}
	t.Cleanup(stop)

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	deadline := time.Now().Add(20 * time.Second)
	readyOK := false
	for time.Now().Before(deadline) {
		resp, err := client.Get(base + "/readyz")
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
		logs, _ := os.ReadFile(logPath)
		t.Fatalf("el binario real no quedó listo: %s", logs)
	}
	return &e2eEnv{t: t, base: base, binPath: binPath, client: client, g10URL: g10.URL, g10Mode: &g10Mode, lastRecp: &lastRecp, stop: stop}
}

func (e *e2eEnv) do(method, path string, headers map[string]string, body string) (int, http.Header, []byte) {
	e.t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(e.t.Context(), method, e.base+path, reader)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("X-Request-Id", "ext-"+uuid.NewString()[:8])
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if body != "" && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, data
}

func assertStatus(t *testing.T, got, want int, label string, body []byte) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: HTTP %d, esperado %d: %s", label, got, want, body)
	}
}

func TestRealBinaryExtendedFlows(t *testing.T) {
	dsn := setupE2EDB(t)
	binPath := buildRealBinary(t)

	// Verify invalid configurations exit cleanly with code != 0 (covers config.go validation branches).
	for _, extra := range [][]string{
		{"API_ENV=invalid"},
		{"API_ENV=prod", "API_PORT=9999"},
		{"API_ENV=dev", "API_PORT=8080", "DATABASE_URL=http://invalid"},
		{"API_ENV=dev", "API_PORT=8080", "DATABASE_URL=" + dsn, "FRONTEND_URL=ftp://bad"},
		{"API_ENV=dev", "API_PORT=8080", "DATABASE_URL=" + dsn, "FRONTEND_URL=http://127.0.0.1:5190", "TZ=UTC"},
		{"API_ENV=dev", "API_PORT=8080", "DATABASE_URL=" + dsn, "FRONTEND_URL=http://127.0.0.1:5190", "TZ=America/Santiago", "AUTH_JWKS_URL=http://insecure"},
		{"API_ENV=dev", "API_PORT=8080", "DATABASE_URL=" + dsn, "FRONTEND_URL=http://127.0.0.1:5190", "TZ=America/Santiago", "AUTH_JWKS_URL=https://auth.example/jwks"},
		{"API_ENV=dev", "API_PORT=8080", "DATABASE_URL=" + dsn, "FRONTEND_URL=http://127.0.0.1:5190", "TZ=America/Santiago", "AUTH_JWKS_URL=https://auth.example/jwks", "BOOKING_JWT_ISSUER=https://auth.example"},
		{"API_ENV=dev", "API_PORT=8080", "DATABASE_URL=" + dsn, "FRONTEND_URL=http://127.0.0.1:5190", "TZ=America/Santiago", "AUTH_JWKS_URL=https://auth.example/jwks", "BOOKING_JWT_ISSUER=https://auth.example", "BOOKING_JWT_AUDIENCE=agenda"},
		{"API_ENV=dev", "API_PORT=8080", "DATABASE_URL=" + dsn, "FRONTEND_URL=http://127.0.0.1:5190", "TZ=America/Santiago", "NOTIFICACIONES_URL=ftp://bad"},
		{"API_ENV=dev", "API_PORT=8080", "DATABASE_URL=" + dsn, "FRONTEND_URL=http://127.0.0.1:5190", "TZ=America/Santiago", "NOTIFICACIONES_DEMO_DESTINATARIO=replace-with-email"},
		{"API_ENV=dev", "API_PORT=8080", "DATABASE_URL=" + dsn, "FRONTEND_URL=http://127.0.0.1:5190", "TZ=America/Santiago", "PGPASSWORD=replace-with-pass"},
	} {
		badCfg := exec.CommandContext(t.Context(), binPath)
		badCfg.Env = append(os.Environ(), extra...)
		if covDir := os.Getenv("BOOKING_E2E_COVERDIR"); covDir != "" {
			badCfg.Env = append(badCfg.Env, "GOCOVERDIR="+covDir)
		}
		if err := badCfg.Run(); err == nil {
			t.Fatalf("se esperaba fallo con config inválida: %v", extra)
		}
	}

	e := startRealServer(t, dsn, binPath, []string{"NOTIFICACIONES_DEMO_DESTINATARIO=ext@usach.cl"}, true)
	if strings.HasSuffix(e.base, ":8080") {
		hc := exec.CommandContext(t.Context(), binPath, "healthcheck")
		if covDir := os.Getenv("BOOKING_E2E_COVERDIR"); covDir != "" {
			hc.Env = append(os.Environ(), "GOCOVERDIR="+covDir)
		}
		if out, err := hc.CombinedOutput(); err != nil {
			t.Fatalf("healthcheck falló: %v\n%s", err, out)
		}
	}

	adminH := map[string]string{"Authorization": "Bearer demo-admin"}
	userH := map[string]string{"Authorization": "Bearer demo-user"}

	// Docs, CORS preflight, and unknown route handling.
	st, hdr, _ := e.do(http.MethodGet, "/api/docs", nil, "")
	assertStatus(t, st, http.StatusTemporaryRedirect, "/api/docs redirect", nil)
	if hdr.Get("Location") != "/api/docs/" {
		t.Fatalf("Location inesperado: %q", hdr.Get("Location"))
	}
	st, _, body := e.do(http.MethodGet, "/api/docs/", nil, "")
	assertStatus(t, st, http.StatusOK, "/api/docs/ html", body)
	st, _, body = e.do(http.MethodGet, "/api/docs/openapi.yaml", nil, "")
	assertStatus(t, st, http.StatusOK, "/api/docs/openapi.yaml", body)
	st, _, body = e.do(http.MethodGet, "/api/docs/noexiste.js", nil, "")
	assertStatus(t, st, http.StatusNotFound, "/api/docs/noexiste.js", body)
	st, hdr, body = e.do(http.MethodOptions, "/api/v1/reservas", map[string]string{"Origin": "http://127.0.0.1:5190"}, "")
	assertStatus(t, st, http.StatusNoContent, "CORS preflight", body)
	if hdr.Get("Access-Control-Allow-Origin") != "http://127.0.0.1:5190" {
		t.Fatalf("CORS Allow-Origin inesperado: %q", hdr.Get("Access-Control-Allow-Origin"))
	}
	st, _, body = e.do(http.MethodGet, "/ruta-que-no-existe", nil, "")
	assertStatus(t, st, http.StatusNotFound, "404 fallback", body)
	st, _, body = e.do(http.MethodGet, "/api/v1/reservas", map[string]string{"X-Mock-Role": "user"}, "")
	assertStatus(t, st, http.StatusOK, "X-Mock-Role user", body)
	st, _, body = e.do(http.MethodGet, "/api/v1/admin/reservas", map[string]string{"X-Mock-Role": "admin"}, "")
	assertStatus(t, st, http.StatusOK, "X-Mock-Role admin", body)
	st, _, body = e.do(http.MethodGet, "/api/v1/reservas", userH, `{"unexpected":true}`)
	assertStatus(t, st, http.StatusBadRequest, "GET with body", body)

	// Input validation errors across params, headers, and JSON body.
	st, _, body = e.do(http.MethodPost, "/api/v1/recursos", map[string]string{"Authorization": "Bearer demo-admin", "Content-Type": "text/plain"}, `{"name":"x"}`)
	assertStatus(t, st, http.StatusBadRequest, "bad content-type", body)
	st, _, body = e.do(http.MethodPost, "/api/v1/recursos", adminH, `{"name":"x"`)
	assertStatus(t, st, http.StatusBadRequest, "bad json", body)
	st, _, body = e.do(http.MethodPost, "/api/v1/recursos", adminH, `{"name":"x","enabled":true,"timeZone":"America/Santiago","policy":{"cancellationNoticeSeconds":0,"minDurationSeconds":60,"maxDurationSeconds":120,"slotDurationSeconds":60},"extra":1}`)
	assertStatus(t, st, http.StatusBadRequest, "unknown field", body)
	for _, invalidBody := range []string{
		`{"name":"x","enabled":"si","timeZone":"America/Santiago","policy":{"cancellationNoticeSeconds":0,"minDurationSeconds":60,"maxDurationSeconds":120,"slotDurationSeconds":60}}`,
		`{"name":"x","enabled":true,"timeZone":"America/Santiago","policy":{"cancellationNoticeSeconds":0,"minDurationSeconds":30,"maxDurationSeconds":120,"slotDurationSeconds":60}}`,
		`{"name":"x","enabled":true,"timeZone":"America/Santiago","policy":{"cancellationNoticeSeconds":0,"minDurationSeconds":60,"maxDurationSeconds":120,"slotDurationSeconds":60},"attributes":{"k":"v"}}`,
		`{"name":"x","enabled":true,"timeZone":"America/Santiago","policy":{"cancellationNoticeSeconds":0,"minDurationSeconds":60,"maxDurationSeconds":120,"slotDurationSeconds":60},"externalReference":{"system":""}}`,
		`{"name":"x","enabled":true,"timeZone":"America/Santiago","policy":{"cancellationNoticeSeconds":0,"minDurationSeconds":60,"maxDurationSeconds":120,"slotDurationSeconds":60},"weeklySchedule":[{"dayOfWeek":9,"startLocalTime":"09:00","endLocalTime":"10:00"}]}`,
		`{"name":"x","enabled":true,"timeZone":"America/Santiago","policy":{"cancellationNoticeSeconds":0,"minDurationSeconds":60,"maxDurationSeconds":120,"slotDurationSeconds":60},"weeklySchedule":[{"dayOfWeek":1,"startLocalTime":"25:00","endLocalTime":"10:00"}]}`,
	} {
		st, _, body = e.do(http.MethodPost, "/api/v1/recursos", adminH, invalidBody)
		assertStatus(t, st, http.StatusBadRequest, "invalid resource body", body)
	}
	st, _, body = e.do(http.MethodPatch, "/api/v1/recursos/"+uuid.NewString(), adminH, `{"expectedVersion":0,"name":"x"}`)
	assertStatus(t, st, http.StatusBadRequest, "expectedVersion 0", body)
	st, _, body = e.do(http.MethodPost, "/api/v1/recursos/"+uuid.NewString()+"/bloqueos", adminH, `{"startAt":"no-fecha","endAt":"2030-01-01T10:00:00Z","reason":"x"}`)
	assertStatus(t, st, http.StatusBadRequest, "invalid closure date", body)
	st, _, body = e.do(http.MethodPost, "/api/v1/reservas", map[string]string{"Authorization": "Bearer demo-user", "Idempotency-Key": uuid.NewString()}, `{"resourceId":"no-uuid","startAt":"2030-01-01T10:00:00Z","endAt":"2030-01-01T11:00:00Z"}`)
	assertStatus(t, st, http.StatusBadRequest, "invalid resourceId in body", body)
	st, _, body = e.do(http.MethodGet, "/api/v1/reservas/no-es-uuid", userH, "")
	assertStatus(t, st, http.StatusBadRequest, "invalid uuid", body)
	st, _, body = e.do(http.MethodPost, "/api/v1/reservas", userH, `{"resourceId":"00000000-0000-4000-8000-100000000001","startAt":"2030-01-01T12:00:00Z","endAt":"2030-01-01T13:00:00Z"}`)
	assertStatus(t, st, http.StatusBadRequest, "missing idempotency key", body)
	for _, q := range []string{
		"/api/v1/recursos?enabled=quizas",
		"/api/v1/recursos?limit=0",
		"/api/v1/recursos?cursor=invalido",
		"/api/v1/reservas?status=pendiente",
		"/api/v1/reservas?resourceId=mal",
		"/api/v1/reservas?from=2030-01-01T00:00:00Z",
		"/api/v1/reservas?filtro=x",
	} {
		st, _, body = e.do(http.MethodGet, q, userH, "")
		assertStatus(t, st, http.StatusBadRequest, "bad query "+q, body)
	}

	// Choose a future day (+5 days) and next day (+6 days) for schedule & cross-resource tests.
	day1 := time.Now().UTC().Add(120 * time.Hour)
	wd1 := int(day1.Weekday())
	if wd1 == 0 {
		wd1 = 7
	}
	day2 := day1.Add(24 * time.Hour)
	wd2 := int(day2.Weekday())
	if wd2 == 0 {
		wd2 = 7
	}

	// Resource policy/TZ/schedule validation failures -> 422.
	st, _, body = e.do(http.MethodPost, "/api/v1/recursos", adminH, `{"name":"TZ Mal","enabled":true,"timeZone":"Local","policy":{"cancellationNoticeSeconds":0,"minDurationSeconds":3600,"maxDurationSeconds":3600,"slotDurationSeconds":3600}}`)
	assertStatus(t, st, http.StatusUnprocessableEntity, "invalid TZ", body)
	st, _, body = e.do(http.MethodPost, "/api/v1/recursos", adminH, `{"name":"Pol Mal","enabled":true,"timeZone":"America/Santiago","policy":{"cancellationNoticeSeconds":0,"minDurationSeconds":7200,"maxDurationSeconds":3600,"slotDurationSeconds":3600}}`)
	assertStatus(t, st, http.StatusUnprocessableEntity, "invalid policy", body)
	st, _, body = e.do(http.MethodPost, "/api/v1/recursos", adminH, fmt.Sprintf(`{"name":"Solape","enabled":true,"timeZone":"America/Santiago","policy":{"cancellationNoticeSeconds":0,"minDurationSeconds":3600,"maxDurationSeconds":3600,"slotDurationSeconds":3600},"weeklySchedule":[{"dayOfWeek":%d,"startLocalTime":"09:00","endLocalTime":"12:00"},{"dayOfWeek":%d,"startLocalTime":"11:00","endLocalTime":"13:00"}]}`, wd1, wd1))
	assertStatus(t, st, http.StatusUnprocessableEntity, "overlapping schedule", body)

	// Create enabled Resource A (with externalReference), enabled Resource B, and disabled Resource C.
	createRes := func(name string, enabled bool, wd int, ext string) string {
		payload := fmt.Sprintf(`{"name":"%s","enabled":%t,"timeZone":"America/Santiago","policy":{"cancellationNoticeSeconds":3600,"minDurationSeconds":3600,"maxDurationSeconds":7200,"slotDurationSeconds":3600}%s,"weeklySchedule":[{"dayOfWeek":%d,"startLocalTime":"09:00","endLocalTime":"18:00"}]}`, name, enabled, ext, wd)
		st, _, raw := e.do(http.MethodPost, "/api/v1/recursos", adminH, payload)
		assertStatus(t, st, http.StatusCreated, "create "+name, raw)
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &out); err != nil || out.ID == "" {
			t.Fatalf("resource id faltante: %s", raw)
		}
		return out.ID
	}
	resA := createRes("Sala Ext A "+uuid.NewString()[:6], true, wd1, `,"externalReference":{"system":"inventario","id":"sala-a"}`)
	resB := createRes("Sala Ext B "+uuid.NewString()[:6], true, wd1, "")
	resDisabled := createRes("Sala Deshabilitada "+uuid.NewString()[:6], false, wd1, "")

	// List resources with limit=1 & cursor pagination, plus enabled=false, plus GetResourceDetail.
	st, _, rawPage1 := e.do(http.MethodGet, "/api/v1/recursos?enabled=true&limit=1", userH, "")
	assertStatus(t, st, http.StatusOK, "listResources page1", rawPage1)
	var page1 struct {
		Items      []json.RawMessage `json:"items"`
		NextCursor *string           `json:"nextCursor"`
	}
	if err := json.Unmarshal(rawPage1, &page1); err != nil || len(page1.Items) != 1 || page1.NextCursor == nil {
		t.Fatalf("paginación de recursos inesperada: %s", rawPage1)
	}
	st, _, body = e.do(http.MethodGet, "/api/v1/recursos?enabled=true&limit=1&cursor="+*page1.NextCursor, userH, "")
	assertStatus(t, st, http.StatusOK, "listResources page2", body)
	st, _, body = e.do(http.MethodGet, "/api/v1/recursos?enabled=false", userH, "")
	assertStatus(t, st, http.StatusOK, "listResources disabled", body)
	st, _, body = e.do(http.MethodGet, "/api/v1/recursos/"+resA, adminH, "")
	assertStatus(t, st, http.StatusOK, "getResource", body)
	st, _, body = e.do(http.MethodGet, "/api/v1/recursos/"+uuid.NewString(), adminH, "")
	assertStatus(t, st, http.StatusNotFound, "getResource 404", body)

	// Disabled resource availability & booking attempt.
	from := day1.Format("2006-01-02") + "T00:00:00Z"
	to := day2.Add(24*time.Hour).Format("2006-01-02") + "T00:00:00Z"
	st, _, body = e.do(http.MethodGet, "/api/v1/recursos/"+resDisabled+"/disponibilidades?from="+from+"&to="+to, userH, "")
	assertStatus(t, st, http.StatusOK, "availability disabled", body)
	st, _, body = e.do(http.MethodGet, "/api/v1/recursos/"+resA+"/disponibilidades?from=2026-01-01T00:00:00Z&to=2026-03-01T00:00:00Z", userH, "")
	assertStatus(t, st, http.StatusBadRequest, "availability > 31 days", body)
	st, _, body = e.do(http.MethodGet, "/api/v1/recursos/"+resA+"/disponibilidades?from="+from+"&to="+to+"&extra=1", userH, "")
	assertStatus(t, st, http.StatusBadRequest, "availability extra query", body)

	// Update resource metadata (PATCH), stale version conflict, and schedule update (PUT).
	st, _, body = e.do(http.MethodPatch, "/api/v1/recursos/"+resB, adminH, `{"expectedVersion":1,"name":"Sala Ext B Renombrada","externalReference":{"system":"inventario","id":"sala-b"}}`)
	assertStatus(t, st, http.StatusOK, "patch resource", body)
	st, _, body = e.do(http.MethodPatch, "/api/v1/recursos/"+resB, adminH, `{"expectedVersion":1,"name":"Stale"}`)
	assertStatus(t, st, http.StatusConflict, "patch resource stale version", body)
	st, _, body = e.do(http.MethodPut, "/api/v1/recursos/"+resB+"/horarios", adminH, fmt.Sprintf(`{"expectedVersion":2,"policy":{"cancellationNoticeSeconds":3600,"minDurationSeconds":3600,"maxDurationSeconds":7200,"slotDurationSeconds":3600},"weeklySchedule":[{"dayOfWeek":%d,"startLocalTime":"09:00","endLocalTime":"18:00"},{"dayOfWeek":%d,"startLocalTime":"09:00","endLocalTime":"18:00"}]}`, wd1, wd2))
	assertStatus(t, st, http.StatusOK, "put resource schedule", body)
	st, _, body = e.do(http.MethodPut, "/api/v1/recursos/"+resB+"/horarios", adminH, fmt.Sprintf(`{"expectedVersion":2,"policy":{"cancellationNoticeSeconds":3600,"minDurationSeconds":3600,"maxDurationSeconds":7200,"slotDurationSeconds":3600},"weeklySchedule":[{"dayOfWeek":%d,"startLocalTime":"09:00","endLocalTime":"18:00"}]}`, wd1))
	assertStatus(t, st, http.StatusConflict, "put resource schedule stale", body)
	st, _, body = e.do(http.MethodPut, "/api/v1/recursos/"+resB+"/horarios", adminH, fmt.Sprintf(`{"expectedVersion":3,"policy":{"cancellationNoticeSeconds":3600,"minDurationSeconds":3600,"maxDurationSeconds":7200,"slotDurationSeconds":3600},"weeklySchedule":[{"dayOfWeek":%d,"startLocalTime":"14:00","endLocalTime":"12:00"}]}`, wd1))
	assertStatus(t, st, http.StatusUnprocessableEntity, "put resource schedule bad interval", body)

	// Fetch availability on resA, create closure on slot0, verify availability subtracts closure, then delete closure.
	st, _, rawAvail := e.do(http.MethodGet, "/api/v1/recursos/"+resA+"/disponibilidades?from="+from+"&to="+to, userH, "")
	assertStatus(t, st, http.StatusOK, "avail resA", rawAvail)
	var avail struct {
		AvailableSlots []struct {
			StartAt string `json:"startAt"`
			EndAt   string `json:"endAt"`
		} `json:"availableSlots"`
	}
	if err := json.Unmarshal(rawAvail, &avail); err != nil || len(avail.AvailableSlots) < 4 {
		t.Fatalf("slots insuficientes: %s", rawAvail)
	}
	slot0, slot1, slot2 := avail.AvailableSlots[0], avail.AvailableSlots[1], avail.AvailableSlots[2]

	st, _, rawClosure := e.do(http.MethodPost, "/api/v1/recursos/"+resA+"/bloqueos", adminH, fmt.Sprintf(`{"startAt":"%s","endAt":"%s","reason":"Limpieza"}`, slot0.StartAt, slot0.EndAt))
	assertStatus(t, st, http.StatusCreated, "create closure", rawClosure)
	var closure struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rawClosure, &closure)

	st, _, body = e.do(http.MethodGet, "/api/v1/recursos/"+resA+"/disponibilidades?from="+from+"&to="+to, userH, "")
	assertStatus(t, st, http.StatusOK, "avail resA with closure", body)
	st, _, body = e.do(http.MethodPost, "/api/v1/reservas", map[string]string{"Authorization": "Bearer demo-user", "Idempotency-Key": uuid.NewString()}, fmt.Sprintf(`{"resourceId":"%s","startAt":"%s","endAt":"%s"}`, resA, slot0.StartAt, slot0.EndAt))
	assertStatus(t, st, http.StatusConflict, "book blocked slot", body)
	st, _, body = e.do(http.MethodDelete, "/api/v1/recursos/"+resA+"/bloqueos/"+closure.ID, adminH, "")
	assertStatus(t, st, http.StatusNoContent, "delete closure", body)
	st, _, body = e.do(http.MethodDelete, "/api/v1/recursos/"+resA+"/bloqueos/"+closure.ID, adminH, "")
	assertStatus(t, st, http.StatusNotFound, "delete closure again", body)

	// G10 unexpected status and malformed JSON responses -> 503 + rollback.
	e.g10Mode.Store(2)
	st, _, body = e.do(http.MethodPost, "/api/v1/reservas", map[string]string{"Authorization": "Bearer demo-user", "Idempotency-Key": uuid.NewString()}, fmt.Sprintf(`{"resourceId":"%s","startAt":"%s","endAt":"%s"}`, resA, slot1.StartAt, slot1.EndAt))
	assertStatus(t, st, http.StatusServiceUnavailable, "g10 estado fallido", body)
	e.g10Mode.Store(3)
	st, _, body = e.do(http.MethodPost, "/api/v1/reservas", map[string]string{"Authorization": "Bearer demo-user", "Idempotency-Key": uuid.NewString()}, fmt.Sprintf(`{"resourceId":"%s","startAt":"%s","endAt":"%s"}`, resA, slot1.StartAt, slot1.EndAt))
	assertStatus(t, st, http.StatusServiceUnavailable, "g10 bad json", body)
	e.g10Mode.Store(0)

	// Book slot1 on resA and slot2 on resA, check disabled booking & unaligned booking.
	st, _, body = e.do(http.MethodPost, "/api/v1/reservas", map[string]string{"Authorization": "Bearer demo-user", "Idempotency-Key": uuid.NewString()}, fmt.Sprintf(`{"resourceId":"%s","startAt":"%s","endAt":"%s"}`, resDisabled, slot1.StartAt, slot1.EndAt))
	assertStatus(t, st, http.StatusConflict, "book disabled resource", body)
	st, _, body = e.do(http.MethodPost, "/api/v1/reservas", map[string]string{"Authorization": "Bearer demo-user", "Idempotency-Key": uuid.NewString()}, fmt.Sprintf(`{"resourceId":"%s","startAt":"2020-01-01T10:00:00Z","endAt":"2020-01-01T11:00:00Z"}`, resA))
	assertStatus(t, st, http.StatusUnprocessableEntity, "book past slot", body)
	st, _, body = e.do(http.MethodPost, "/api/v1/reservas", map[string]string{"Authorization": "Bearer demo-user", "Idempotency-Key": uuid.NewString()}, fmt.Sprintf(`{"resourceId":"%s","startAt":"%s","endAt":"%s"}`, resA, slot1.StartAt, slot2.EndAt))
	assertStatus(t, st, http.StatusUnprocessableEntity, "book unaligned slot", body)

	bookOK := func(resID, startAt, endAt string) (string, int64) {
		st, _, raw := e.do(http.MethodPost, "/api/v1/reservas", map[string]string{"Authorization": "Bearer demo-user", "Idempotency-Key": uuid.NewString()}, fmt.Sprintf(`{"resourceId":"%s","startAt":"%s","endAt":"%s"}`, resID, startAt, endAt))
		assertStatus(t, st, http.StatusCreated, "create reservation", raw)
		var out struct {
			ID      string `json:"id"`
			Version int64  `json:"version"`
		}
		_ = json.Unmarshal(raw, &out)
		return out.ID, out.Version
	}
	resv1, v1 := bookOK(resA, slot1.StartAt, slot1.EndAt)
	_, _ = bookOK(resA, slot2.StartAt, slot2.EndAt)

	// GetReservation, listReservations filters + pagination, listAdminReservations.
	st, _, body = e.do(http.MethodGet, "/api/v1/reservas/"+resv1, userH, "")
	assertStatus(t, st, http.StatusOK, "getReservation", body)
	st, _, body = e.do(http.MethodGet, "/api/v1/reservas/"+uuid.NewString(), userH, "")
	assertStatus(t, st, http.StatusNotFound, "getReservation 404", body)
	st, _, rawRPage := e.do(http.MethodGet, "/api/v1/reservas?resourceId="+resA+"&status=confirmed&from="+from+"&to="+to+"&limit=1", userH, "")
	assertStatus(t, st, http.StatusOK, "listReservations filtered", rawRPage)
	var rPage struct {
		NextCursor *string `json:"nextCursor"`
	}
	_ = json.Unmarshal(rawRPage, &rPage)
	if rPage.NextCursor == nil {
		t.Fatalf("se esperaba nextCursor en reservas filtradas: %s", rawRPage)
	}
	st, _, body = e.do(http.MethodGet, "/api/v1/reservas?resourceId="+resA+"&status=confirmed&from="+from+"&to="+to+"&limit=1&cursor="+*rPage.NextCursor, userH, "")
	assertStatus(t, st, http.StatusOK, "listReservations page2", body)
	st, _, body = e.do(http.MethodGet, "/api/v1/admin/reservas?resourceId="+resA+"&limit=1", adminH, "")
	assertStatus(t, st, http.StatusOK, "listAdminReservations", body)

	// Move reservation from resA to resB (exercises cross-resource locking in UpdateReservation).
	st, _, rawAvailB := e.do(http.MethodGet, "/api/v1/recursos/"+resB+"/disponibilidades?from="+from+"&to="+to, userH, "")
	assertStatus(t, st, http.StatusOK, "avail resB", rawAvailB)
	var availB struct {
		AvailableSlots []struct {
			StartAt string `json:"startAt"`
			EndAt   string `json:"endAt"`
		} `json:"availableSlots"`
	}
	_ = json.Unmarshal(rawAvailB, &availB)
	slotB0 := availB.AvailableSlots[0]
	st, _, body = e.do(http.MethodPatch, "/api/v1/reservas/"+resv1, userH, fmt.Sprintf(`{"expectedVersion":%d,"resourceId":"%s","startAt":"%s","endAt":"%s"}`, v1, resB, slotB0.StartAt, slotB0.EndAt))
	assertStatus(t, st, http.StatusOK, "move reservation to resB", body)
	st, _, body = e.do(http.MethodPatch, "/api/v1/reservas/"+resv1, userH, fmt.Sprintf(`{"expectedVersion":%d,"resourceId":"%s"}`, v1, resA))
	assertStatus(t, st, http.StatusConflict, "stale update reservation", body)

	// REQ-012 conflicts on resA (which still has slot2 confirmed): schedule removal & timezone change.
	st, _, body = e.do(http.MethodPut, "/api/v1/recursos/"+resA+"/horarios", adminH, fmt.Sprintf(`{"expectedVersion":1,"policy":{"cancellationNoticeSeconds":3600,"minDurationSeconds":3600,"maxDurationSeconds":7200,"slotDurationSeconds":3600},"weeklySchedule":[{"dayOfWeek":%d,"startLocalTime":"09:00","endLocalTime":"10:00"}]}`, wd2))
	assertStatus(t, st, http.StatusConflict, "schedule change conflicts confirmed reservation", body)
	st, _, body = e.do(http.MethodPatch, "/api/v1/recursos/"+resA, adminH, `{"expectedVersion":1,"timeZone":"Asia/Tokyo"}`)
	assertStatus(t, st, http.StatusConflict, "timezone change conflicts confirmed reservation", body)

	// Cancel resv1 (version=2) and verify PATCH on cancelled reservation -> 409 RESERVATION_STATE_CONFLICT.
	st, _, body = e.do(http.MethodPost, "/api/v1/reservas/"+resv1+"/cancelaciones", userH, `{"expectedVersion":2}`)
	assertStatus(t, st, http.StatusOK, "cancel resv1", body)
	st, _, body = e.do(http.MethodPatch, "/api/v1/reservas/"+resv1, userH, fmt.Sprintf(`{"expectedVersion":3,"startAt":"%s","endAt":"%s"}`, slot0.StartAt, slot0.EndAt))
	assertStatus(t, st, http.StatusConflict, "update cancelled reservation", body)

	// Disabling resB now succeeds because resv1 was cancelled; verify adjacent rules merge & cancellation window closed.
	st, _, body = e.do(http.MethodPatch, "/api/v1/recursos/"+resB, adminH, `{"expectedVersion":3,"enabled":false}`)
	assertStatus(t, st, http.StatusOK, "disable resource without confirmed reservations", body)

	// Create resource with adjacent weekly windows (09:00-12:00 + 12:00-15:00) and long notice (10 days) to test mergeIntervals + CANCELLATION_WINDOW_CLOSED.
	st, _, rawMergeRes := e.do(http.MethodPost, "/api/v1/recursos", adminH, fmt.Sprintf(`{"name":"Sala Notice %s","enabled":true,"timeZone":"America/Santiago","policy":{"cancellationNoticeSeconds":864000,"minDurationSeconds":3600,"maxDurationSeconds":7200,"slotDurationSeconds":3600},"weeklySchedule":[{"dayOfWeek":%d,"startLocalTime":"09:00","endLocalTime":"12:00"},{"dayOfWeek":%d,"startLocalTime":"12:00","endLocalTime":"15:00"}]}`, uuid.NewString()[:6], wd1, wd1))
	assertStatus(t, st, http.StatusCreated, "create adjacent resource", rawMergeRes)
	var mergeRes struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rawMergeRes, &mergeRes)
	st, _, rawMergeAvail := e.do(http.MethodGet, "/api/v1/recursos/"+mergeRes.ID+"/disponibilidades?from="+from+"&to="+to, userH, "")
	assertStatus(t, st, http.StatusOK, "avail adjacent resource", rawMergeAvail)
	var mAvail struct {
		AvailableSlots []struct {
			StartAt string `json:"startAt"`
			EndAt   string `json:"endAt"`
		} `json:"availableSlots"`
	}
	_ = json.Unmarshal(rawMergeAvail, &mAvail)
	mSlot0, mSlot1 := mAvail.AvailableSlots[0], mAvail.AvailableSlots[1]
	// Middle closure splits open window in two.
	st, _, _ = e.do(http.MethodPost, "/api/v1/recursos/"+mergeRes.ID+"/bloqueos", adminH, fmt.Sprintf(`{"startAt":"%s","endAt":"%s","reason":"Split"}`, mSlot1.StartAt, mSlot1.EndAt))
	st, _, body = e.do(http.MethodGet, "/api/v1/recursos/"+mergeRes.ID+"/disponibilidades?from="+from+"&to="+to, userH, "")
	assertStatus(t, st, http.StatusOK, "avail split window", body)
	lockedResv, lockedVer := bookOK(mergeRes.ID, mSlot0.StartAt, mSlot0.EndAt)
	st, _, body = e.do(http.MethodPatch, "/api/v1/reservas/"+lockedResv, userH, fmt.Sprintf(`{"expectedVersion":%d,"startAt":"%s","endAt":"%s"}`, lockedVer, mAvail.AvailableSlots[2].StartAt, mAvail.AvailableSlots[2].EndAt))
	assertStatus(t, st, http.StatusUnprocessableEntity, "update reservation after cancellation window closed", body)
	st, _, body = e.do(http.MethodPost, "/api/v1/reservas/"+lockedResv+"/cancelaciones", userH, fmt.Sprintf(`{"expectedVersion":%d}`, lockedVer))
	assertStatus(t, st, http.StatusUnprocessableEntity, "cancel reservation after cancellation window closed", body)
	// UpdateReservation failure modes: nonexistent resource, disabled resource, invalid interval, unaligned slot, blocked slot.
	resv2, v2 := bookOK(resA, slot0.StartAt, slot0.EndAt)
	st, _, body = e.do(http.MethodPatch, "/api/v1/reservas/"+resv2, userH, fmt.Sprintf(`{"expectedVersion":%d,"resourceId":"%s"}`, v2, uuid.NewString()))
	assertStatus(t, st, http.StatusNotFound, "move to nonexistent resource", body)
	st, _, body = e.do(http.MethodPatch, "/api/v1/reservas/"+resv2, userH, fmt.Sprintf(`{"expectedVersion":%d,"resourceId":"%s"}`, v2, resDisabled))
	assertStatus(t, st, http.StatusConflict, "move to disabled resource", body)
	st, _, body = e.do(http.MethodPatch, "/api/v1/reservas/"+resv2, userH, fmt.Sprintf(`{"expectedVersion":%d,"startAt":"%s","endAt":"%s"}`, v2, slot0.EndAt, slot0.StartAt))
	assertStatus(t, st, http.StatusUnprocessableEntity, "patch invalid interval", body)
	st, _, body = e.do(http.MethodPatch, "/api/v1/reservas/"+resv2, userH, fmt.Sprintf(`{"expectedVersion":%d,"startAt":"%s","endAt":"%s"}`, v2, slot0.StartAt, slot1.EndAt))
	assertStatus(t, st, http.StatusUnprocessableEntity, "patch unaligned slot", body)
	st, _, body = e.do(http.MethodPatch, "/api/v1/reservas/"+resv2, userH, fmt.Sprintf(`{"expectedVersion":%d,"startAt":"%s","endAt":"%s"}`, v2, slot2.StartAt, slot2.EndAt))
	assertStatus(t, st, http.StatusConflict, "patch overlapping confirmed slot", body)
}

func TestRealBinaryJWTAuth(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("crypto/x509 en Windows no lee SSL_CERT_FILE; el E2E con JWKS TLS corre en Linux (CI y coverage-api.sh)")
	}
	dsn := setupE2EDB(t)
	binPath := buildRealBinary(t)

	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "e2e-rsa-1"
	nB64 := base64.RawURLEncoding.EncodeToString(privateKey.N.Bytes())
	eB64 := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(privateKey.E)).Bytes())
	jwksBody, _ := json.Marshal(map[string]any{
		"keys": []map[string]string{{
			"kty": "RSA", "kid": kid, "use": "sig", "alg": "RS256", "n": nB64, "e": eB64,
		}},
	})
	jwksSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwksBody)
	}))
	t.Cleanup(jwksSrv.Close)

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: jwksSrv.Certificate().Raw})
	certPath := filepath.Join(t.TempDir(), "jwks-ca.pem")
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	// Preserve system CAs if present by pointing SSL_CERT_FILE to our test CA (the binary only calls this TLS server).
	if _, err := x509.ParseCertificate(jwksSrv.Certificate().Raw); err != nil {
		t.Fatal(err)
	}

	const issuer = "https://identidad.test"
	const audience = "bookingms"
	const cookieName = "agenda_session"

	e := startRealServer(t, dsn, binPath, []string{
		"SSL_CERT_FILE=" + certPath,
		"AUTH_JWKS_URL=" + jwksSrv.URL + "/jwks.json",
		"AUTH_COOKIE_NAME=" + cookieName,
		"BOOKING_JWT_ISSUER=" + issuer,
		"BOOKING_JWT_AUDIENCE=" + audience,
	}, false)

	signJWT := func(sub, email string, lifetime time.Duration, perms ...string) string {
		claims := struct {
			jwt.RegisteredClaims
			Permissions []string `json:"permissions"`
			Email       string   `json:"email,omitempty"`
		}{
			RegisteredClaims: jwt.RegisteredClaims{
				Issuer:    issuer,
				Audience:  jwt.ClaimStrings{audience},
				Subject:   sub,
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(lifetime)),
			},
			Permissions: perms,
			Email:       email,
		}
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		tok.Header["kid"] = kid
		signed, err := tok.SignedString(privateKey)
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}

	// Unauthenticated, expired, & demo bearer rejected when JWKS is active.
	st, _, body := e.do(http.MethodGet, "/api/v1/reservas", nil, "")
	assertStatus(t, st, http.StatusUnauthorized, "jwt missing", body)
	st, _, body = e.do(http.MethodGet, "/api/v1/reservas", map[string]string{"Authorization": "Bearer demo-admin"}, "")
	assertStatus(t, st, http.StatusUnauthorized, "demo bearer rejected", body)
	expiredJWT := signJWT("jwt-user-1", "jwt@usach.cl", -time.Minute, "reservas:leer")
	st, _, body = e.do(http.MethodGet, "/api/v1/reservas", map[string]string{"Authorization": "Bearer " + expiredJWT}, "")
	assertStatus(t, st, http.StatusUnauthorized, "jwt expired", body)

	// Missing permission -> 403.
	noPerm := signJWT("jwt-user-1", "jwt@usach.cl", time.Minute, "recursos:leer")
	st, _, body = e.do(http.MethodGet, "/api/v1/reservas", map[string]string{"Authorization": "Bearer " + noPerm}, "")
	assertStatus(t, st, http.StatusForbidden, "jwt lacking permission", body)

	// Cookie auth on GET + Origin check on POST.
	userJWT := signJWT("jwt-user-1", "jwt-user@usach.cl", 5*time.Minute, "reservas:leer", "reservas:operar", "recursos:leer")
	st, _, body = e.do(http.MethodGet, "/api/v1/recursos", map[string]string{"Cookie": cookieName + "=" + userJWT}, "")
	assertStatus(t, st, http.StatusOK, "cookie GET", body)
	st, _, body = e.do(http.MethodPost, "/api/v1/reservas", map[string]string{"Cookie": cookieName + "=" + userJWT, "Origin": "https://otro.example"}, `{"resourceId":"00000000-0000-4000-8000-100000000001","startAt":"2030-01-01T10:00:00Z","endAt":"2030-01-01T11:00:00Z"}`)
	assertStatus(t, st, http.StatusForbidden, "cookie POST wrong origin", body)

	// Admin creates a resource via Bearer JWT and user creates a reservation whose notification email comes from JWT claim.
	adminJWT := signJWT("jwt-admin-1", "admin@usach.cl", 5*time.Minute, "recursos:administrar", "reservas:administrar")
	target := time.Now().UTC().Add(144 * time.Hour)
	wd := int(target.Weekday())
	if wd == 0 {
		wd = 7
	}
	resPayload := fmt.Sprintf(`{"name":"Sala JWT %s","enabled":true,"timeZone":"America/Santiago","policy":{"cancellationNoticeSeconds":3600,"minDurationSeconds":3600,"maxDurationSeconds":7200,"slotDurationSeconds":3600},"weeklySchedule":[{"dayOfWeek":%d,"startLocalTime":"09:00","endLocalTime":"15:00"}]}`, uuid.NewString()[:6], wd)
	st, _, rawRes := e.do(http.MethodPost, "/api/v1/recursos", map[string]string{"Authorization": "Bearer " + adminJWT}, resPayload)
	assertStatus(t, st, http.StatusCreated, "jwt admin create resource", rawRes)
	var createdRes struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rawRes, &createdRes)

	from := target.Format("2006-01-02") + "T00:00:00Z"
	to := target.Add(48*time.Hour).Format("2006-01-02") + "T00:00:00Z"
	st, _, rawAvail := e.do(http.MethodGet, "/api/v1/recursos/"+createdRes.ID+"/disponibilidades?from="+from+"&to="+to, map[string]string{"Authorization": "Bearer " + userJWT}, "")
	assertStatus(t, st, http.StatusOK, "jwt user avail", rawAvail)
	var avail struct {
		AvailableSlots []struct {
			StartAt string `json:"startAt"`
			EndAt   string `json:"endAt"`
		} `json:"availableSlots"`
	}
	_ = json.Unmarshal(rawAvail, &avail)
	slot := avail.AvailableSlots[0]

	st, _, body = e.do(http.MethodPost, "/api/v1/reservas", map[string]string{
		"Cookie":          cookieName + "=" + userJWT,
		"Origin":          "http://127.0.0.1:5190",
		"Idempotency-Key": uuid.NewString(),
	}, fmt.Sprintf(`{"resourceId":"%s","startAt":"%s","endAt":"%s"}`, createdRes.ID, slot.StartAt, slot.EndAt))
	assertStatus(t, st, http.StatusCreated, "jwt cookie create reservation", body)
	if got := e.lastRecp.Load().(string); got != "jwt-user@usach.cl" {
		t.Fatalf("destinatario de notificación esperado jwt-user@usach.cl, obtenido %q", got)
	}
}
