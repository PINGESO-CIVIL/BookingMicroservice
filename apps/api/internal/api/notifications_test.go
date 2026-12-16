package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"bookingms/internal/service"
	"bookingms/internal/store/notificaciones"

	googleuuid "github.com/google/uuid"
)

func TestConfirmationThroughNotificationsContract(t *testing.T) {
	var keys []string
	var mu sync.Mutex
	g10 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/notificaciones" ||
			r.Header.Get("Authorization") != "Bearer demo-user" ||
			r.Header.Get("X-Request-Id") != "agenda-test" {
			t.Error("solicitud inesperada a G10")
		}
		key := r.Header.Get("Idempotency-Key")
		if _, err := googleuuid.Parse(key); err != nil {
			t.Errorf("se esperaba una clave UUID: %v", err)
		}
		mu.Lock()
		keys = append(keys, key)
		count := len(keys)
		mu.Unlock()
		var body notificaciones.NotificacionRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
			body.Destinatario != "agenda@example.test" ||
			!strings.Contains(body.Cuerpo, "2026-11-10T22:00:00Z") {
			t.Errorf("payload de confirmación inesperado: %v", err)
		}
		if count == 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if count == 2 {
			w.WriteHeader(http.StatusOK) // G10 devuelve la notificación original al reintentar.
		} else {
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = w.Write([]byte(`{"estado":"enviado_mock"}`))
	}))
	defer g10.Close()

	sender, err := notificaciones.NewSender(g10.URL, "agenda@example.test")
	if err != nil {
		t.Fatal(err)
	}
	st := newStubStore()
	svc := service.New(st)
	svc.SetClock(func() time.Time { return time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC) })
	svc.SetNotifier(sender)
	h := New(svc)

	for _, expected := range []int{201, 201, 503} {
		body := `{"resourceId":"00000000-0000-4000-8000-100000000001","startAt":"2026-11-10T22:00:00Z","endAt":"2026-11-10T23:00:00Z"}`
		req := httptest.NewRequest("POST", "/api/v1/reservas", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer demo-user")
		req.Header.Set("X-Request-Id", "agenda-test")
		req.Header.Set("Idempotency-Key", "intencion-agenda")
		result := httptest.NewRecorder()
		h.ServeHTTP(result, req)
		if result.Code != expected {
			t.Fatalf("HTTP %d, esperado %d: %s", result.Code, expected, result.Body)
		}
		if expected == 503 && !strings.Contains(result.Body.String(), `"requestId":"agenda-test"`) {
			t.Fatalf("se esperaba X-Request-Id propagado en error 503: %s", result.Body)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(keys) != 3 || keys[0] != keys[1] || keys[1] != keys[2] {
		t.Fatal("la misma intención debe usar la misma clave de G10")
	}
}

func TestNotificationsTimeoutReturnsClear503WithoutPersisting(t *testing.T) {
	slowG10 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(500 * time.Millisecond):
			w.WriteHeader(http.StatusCreated)
		case <-r.Context().Done():
		}
	}))
	defer slowG10.Close()

	sender, err := notificaciones.NewSenderWithTimeout(slowG10.URL, "agenda@example.test", 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	st := newStubStore()
	delete(st.reservations, "00000000-0000-4000-8000-200000000099")
	svc := service.New(st)
	svc.SetClock(func() time.Time { return time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC) })
	svc.SetNotifier(sender)
	h := New(svc)

	body := `{"resourceId":"00000000-0000-4000-8000-100000000001","startAt":"2026-11-10T22:00:00Z","endAt":"2026-11-10T23:00:00Z"}`
	req := httptest.NewRequest("POST", "/api/v1/reservas", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer demo-user")
	req.Header.Set("X-Request-Id", "timeout-req-1")
	req.Header.Set("Idempotency-Key", "timeout-key-1")
	result := httptest.NewRecorder()
	h.ServeHTTP(result, req)

	if result.Code != http.StatusServiceUnavailable {
		t.Fatalf("HTTP %d, esperado 503: %s", result.Code, result.Body)
	}
	if !strings.Contains(result.Body.String(), `"code":"SERVICE_UNAVAILABLE"`) ||
		!strings.Contains(result.Body.String(), `"requestId":"timeout-req-1"`) {
		t.Fatalf("respuesta de error poco clara ante timeout: %s", result.Body)
	}
	if _, exists := st.reservations["00000000-0000-4000-8000-200000000099"]; exists {
		t.Fatal("la reserva no debe confirmarse si Notificaciones excede el timeout")
	}
}
