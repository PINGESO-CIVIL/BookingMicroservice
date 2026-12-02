package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"bookingms/internal/service"
)

func newHandler(t *testing.T) http.Handler {
	t.Helper()
	svc := service.New(newStubStore())
	svc.SetClock(func() time.Time { return time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC) })
	return NewWithAuthorizer(svc, nil, "http://127.0.0.1:5190", "")
}

func call(handler http.Handler, method, path, body, token, reqID string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", token)
	request.Header.Set("Idempotency-Key", "demo-key")
	if reqID != "" {
		request.Header.Set("X-Request-Id", reqID)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestAllFourteenOperations(t *testing.T) {
	fixtureJSON, err := os.ReadFile("../store/fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Examples map[string]json.RawMessage `json:"examples"`
	}
	if err := json.Unmarshal(fixtureJSON, &f); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		method, path, example string
		status                int
	}{
		{"GET", "/api/v1/reservas", "", 200},
		{"GET", "/api/v1/admin/reservas", "", 200},
		{"POST", "/api/v1/reservas", "CreateRequest", 201},
		{"GET", "/api/v1/reservas/00000000-0000-4000-8000-200000000001", "", 200},
		{"PATCH", "/api/v1/reservas/00000000-0000-4000-8000-200000000001", "UpdateRequest", 200},
		{"POST", "/api/v1/reservas/00000000-0000-4000-8000-200000000001/cancelaciones", "CancelRequest", 200},
		{"GET", "/api/v1/recursos", "", 200},
		{"POST", "/api/v1/recursos", "CreateResourceRequest", 201},
		{"GET", "/api/v1/recursos/00000000-0000-4000-8000-100000000001", "", 200},
		{"PATCH", "/api/v1/recursos/00000000-0000-4000-8000-100000000001", "UpdateResourceRequest", 200},
		{"PUT", "/api/v1/recursos/00000000-0000-4000-8000-100000000001/horarios", "UpdateResourceScheduleRequest", 200},
		{"POST", "/api/v1/recursos/00000000-0000-4000-8000-100000000001/bloqueos", "CreateResourceClosureRequest", 201},
		{"DELETE", "/api/v1/recursos/00000000-0000-4000-8000-100000000001/bloqueos/00000000-0000-4000-8000-300000000001", "", 204},
		{"GET", "/api/v1/recursos/00000000-0000-4000-8000-100000000001/disponibilidades?from=2026-11-10T03:00:00Z&to=2026-11-11T03:00:00Z", "", 200},
	}
	h := newHandler(t)
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			body := string(f.Examples[tc.example])
			response := call(h, tc.method, tc.path, body, "Bearer demo-admin", "req-test-1")
			if response.Code != tc.status {
				t.Fatalf("status %d, body %s", response.Code, response.Body)
			}
			if response.Header().Get("X-Mock-Response") != "" {
				t.Fatal("X-Mock-Response must not be emitted in persistent mode")
			}
			if tc.status == 204 {
				if response.Body.Len() != 0 {
					t.Fatal("204 must not contain JSON")
				}
				return
			}
			if !json.Valid(response.Body.Bytes()) {
				t.Fatal("invalid JSON")
			}
		})
	}
}

func TestContractInputLimits(t *testing.T) {
	h := newHandler(t)
	resource := "/api/v1/recursos/00000000-0000-4000-8000-100000000001"
	cases := []struct {
		name   string
		method string
		path   string
		body   string
		status int
	}{
		{"malformed UUID", "GET", "/api/v1/reservas/no-es-uuid", "", 400},
		{"malformed filter UUID", "GET", "/api/v1/reservas?resourceId=no-es-uuid", "", 400},
		{"cursor length", "GET", "/api/v1/reservas?cursor=" + strings.Repeat("x", 2049), "", 400},
		{"resource name length", "PATCH", resource, `{"expectedVersion":1,"name":"` + strings.Repeat("á", 129) + `"}`, 400},
		{"unrecognized field", "PATCH", resource, `{"expectedVersion":1,"Enabled":false}`, 400},
		{"explicit null", "PATCH", resource, `{"expectedVersion":1,"enabled":null}`, 400},
		{"explicit false", "PATCH", resource, `{"expectedVersion":1,"enabled":false}`, 200},
		{"large version", "PATCH", resource, `{"expectedVersion":9007199254740992,"enabled":false}`, 400},
		{"missing availability range", "GET", resource + "/disponibilidades", "", 400},
		{"inverted closure interval", "POST", resource + "/bloqueos", `{"startAt":"2026-11-12T18:00:00Z","endAt":"2026-11-12T15:00:00Z","reason":"Mantención"}`, 422},
		{"slot outside min/max policy", "POST", "/api/v1/recursos", `{"name":"Sala","enabled":true,"timeZone":"America/Santiago","policy":{"cancellationNoticeSeconds":0,"minDurationSeconds":3600,"maxDurationSeconds":7200,"slotDurationSeconds":1800}}`, 422},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := call(h, tc.method, tc.path, tc.body, "Bearer demo-admin", "req-limits")
			if response.Code != tc.status {
				t.Fatalf("status %d, expected %d: %s", response.Code, tc.status, response.Body)
			}
		})
	}
}

func TestTransportErrorsAndRequestIDPropagation(t *testing.T) {
	h := newHandler(t)
	cases := []struct {
		method, path, body, token, code string
		status                          int
	}{
		{"GET", "/api/v1/reservas", "", "", "UNAUTHENTICATED", 401},
		{"GET", "/api/v1/recursos/00000000-0000-4000-8000-100000000001", "", "Bearer demo-user", "FORBIDDEN", 403},
		{"GET", "/api/v1/reservas/00000000-0000-4000-8000-200000000999", "", "Bearer demo-user", "RESERVATION_NOT_FOUND", 404},
		{"POST", "/api/v1/reservas", `{"resourceId":"00000000-0000-4000-8000-100000000001","startAt":"2026-11-10T22:00:00Z","endAt":"2026-11-10T23:00:00Z","responsible":{}}`, "Bearer demo-user", "INVALID_REQUEST", 400},
		{"PATCH", "/api/v1/reservas/00000000-0000-4000-8000-200000000001", `{"expectedVersion":1}`, "Bearer demo-user", "INVALID_REQUEST", 400},
		{"POST", "/api/v1/reservas/00000000-0000-4000-8000-200000000001/cancelaciones", `{"expectedVersion":0}`, "Bearer demo-user", "INVALID_REQUEST", 400},
		{"GET", "/api/v1/reservas?limit=101", "", "Bearer demo-user", "INVALID_REQUEST", 400},
		{"GET", "/api/v1/reservas?from=2026-11-10T00:00:00Z", "", "Bearer demo-user", "INVALID_REQUEST", 400},
		{"GET", "/api/v1/recursos/00000000-0000-4000-8000-100000000001/disponibilidades?from=2026-11-10T00:00:00Z&to=2027-01-01T00:00:00Z", "", "Bearer demo-user", "INVALID_REQUEST", 400},
	}
	for _, tc := range cases {
		t.Run(tc.code+tc.path, func(t *testing.T) {
			response := call(h, tc.method, tc.path, tc.body, tc.token, "corr-123")
			if response.Code != tc.status ||
				!strings.HasPrefix(response.Header().Get("Content-Type"), "application/problem+json") ||
				!bytes.Contains(response.Body.Bytes(), []byte(`"code":"`+tc.code+`"`)) ||
				!bytes.Contains(response.Body.Bytes(), []byte(`"requestId":"corr-123"`)) ||
				!bytes.Contains(response.Body.Bytes(), []byte(`"type":"about:blank"`)) {
				t.Fatalf("%d (%s) %s", response.Code, response.Header().Get("Content-Type"), response.Body)
			}
		})
	}
}

func TestRFC9457NoInternalLeak(t *testing.T) {
	st := newStubStore()
	st.listErr = errors.New(`pq: syntax error at or near "SELECT * FROM bookingms.reservations" in /app/internal/store/postgres.go:42`)
	svc := service.New(st)
	h := New(svc)

	res := call(h, "GET", "/api/v1/reservas", "", "Bearer demo-user", "leak-check-1")
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("HTTP %d, esperado 503: %s", res.Code, res.Body)
	}
	if !strings.HasPrefix(res.Header().Get("Content-Type"), "application/problem+json") {
		t.Fatalf("Content-Type inesperado: %q", res.Header().Get("Content-Type"))
	}
	body := res.Body.String()
	for _, forbidden := range []string{"SELECT", "bookingms.reservations", "postgres.go", "pq:"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("la respuesta RFC 9457 filtró detalles internos (%q): %s", forbidden, body)
		}
	}
	var problem ErrorResponse
	if err := json.Unmarshal(res.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if problem.Type != "about:blank" || problem.Status != 503 || problem.Title == "" || problem.Detail == "" ||
		problem.Instance != "/api/v1/reservas" || problem.Code != "SERVICE_UNAVAILABLE" || problem.RequestID != "leak-check-1" {
		t.Fatalf("campos RFC 9457 incompletos: %+v", problem)
	}
}

func TestCORSAndHealthzPersistentMode(t *testing.T) {
	h := newHandler(t)
	health := call(h, "GET", "/healthz", "", "", "")
	if health.Code != 200 || !strings.Contains(health.Body.String(), `"persistent":true`) {
		t.Fatalf("unexpected /healthz response: %d %s", health.Code, health.Body)
	}
	request := httptest.NewRequest("OPTIONS", "/api/v1/reservas", nil)
	request.Header.Set("Origin", "http://127.0.0.1:5190")
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, request)
	if recorder.Code != 204 || recorder.Header().Get("Access-Control-Allow-Origin") != "http://127.0.0.1:5190" {
		t.Fatal("Swagger preflight rejected")
	}
	request.Header.Set("Origin", "https://untrusted.example")
	recorder = httptest.NewRecorder()
	h.ServeHTTP(recorder, request)
	if recorder.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("unexpected origin allowed")
	}
}
