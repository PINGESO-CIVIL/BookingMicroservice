package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPersistedReservationFlow(t *testing.T) {
	base := strings.TrimRight(os.Getenv("BOOKING_E2E_API_URL"), "/")
	if base == "" {
		t.Skip("BOOKING_E2E_API_URL debe apuntar a la API de Compose")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	call := func(method, path, token, idemKey, body string) (int, []byte) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		request.Header.Set("X-Request-Id", uuid.NewString())
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		if idemKey != "" {
			request.Header.Set("Idempotency-Key", idemKey)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, data
	}

	if live, body := call(http.MethodGet, "/healthz", "", "", ""); live != 200 || !strings.Contains(string(body), `"persistent":true`) {
		t.Fatalf("/healthz = %d %s", live, body)
	}
	if ready, body := call(http.MethodGet, "/readyz", "", "", ""); ready != 200 {
		t.Fatalf("/readyz = %d %s", ready, body)
	}
	if forbidden, _ := call(http.MethodGet, "/api/v1/admin/reservas", "demo-user", "", ""); forbidden != 403 {
		t.Fatalf("admin list with demo-user = %d, want 403", forbidden)
	}

	target := time.Now().UTC().Add(72 * time.Hour)
	weekday := int(target.Weekday())
	if weekday == 0 {
		weekday = 7
	}
	resBody := fmt.Sprintf(`{
		"name":"Recurso E2E %s",
		"enabled":true,
		"timeZone":"America/Santiago",
		"policy":{"cancellationNoticeSeconds":3600,"minDurationSeconds":3600,"maxDurationSeconds":7200,"slotDurationSeconds":3600},
		"weeklySchedule":[{"dayOfWeek":%d,"startLocalTime":"10:00","endLocalTime":"18:00"}]
	}`, uuid.NewString()[:8], weekday)
	status, rawRes := call(http.MethodPost, "/api/v1/recursos", "demo-admin", "", resBody)
	if status != 201 {
		t.Fatalf("createResource = %d %s", status, rawRes)
	}
	var resource struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rawRes, &resource); err != nil {
		t.Fatal(err)
	}

	day := target.Format("2006-01-02")
	from := day + "T00:00:00Z"
	to := target.Add(48*time.Hour).Format("2006-01-02") + "T00:00:00Z"
	status, rawAvail := call(http.MethodGet, "/api/v1/recursos/"+resource.ID+"/disponibilidades?from="+from+"&to="+to, "demo-user", "", "")
	if status != 200 {
		t.Fatalf("availability = %d %s", status, rawAvail)
	}
	var avail struct {
		AvailableSlots []struct {
			StartAt string `json:"startAt"`
			EndAt   string `json:"endAt"`
		} `json:"availableSlots"`
	}
	if err := json.Unmarshal(rawAvail, &avail); err != nil || len(avail.AvailableSlots) == 0 {
		t.Fatalf("no available slots: %v %s", err, rawAvail)
	}

	slot := avail.AvailableSlots[0]
	bookBody := fmt.Sprintf(`{"resourceId":"%s","startAt":"%s","endAt":"%s"}`, resource.ID, slot.StartAt, slot.EndAt)
	status, rawCreated := call(http.MethodPost, "/api/v1/reservas", "demo-user", uuid.NewString(), bookBody)
	if status != 201 {
		t.Fatalf("createReservation = %d %s", status, rawCreated)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rawCreated, &created); err != nil || created.ID == "" {
		t.Fatalf("invalid created reservation: %v %s", err, rawCreated)
	}

	status, rawList := call(http.MethodGet, "/api/v1/reservas?resourceId="+resource.ID, "demo-user", "", "")
	var listed struct {
		Items []struct{ ID string }
	}
	if err := json.Unmarshal(rawList, &listed); status != http.StatusOK || err != nil || !slices.ContainsFunc(listed.Items, func(item struct{ ID string }) bool {
		return item.ID == created.ID
	}) {
		t.Fatalf("created reservation not found in persisted list: %d %s", status, rawList)
	}

	if conflict, body := call(http.MethodPost, "/api/v1/reservas", "demo-user", uuid.NewString(), bookBody); conflict != 409 {
		t.Fatalf("expected 409 on double booking, got %d %s", conflict, body)
	}
}
