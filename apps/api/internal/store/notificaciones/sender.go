package notificaciones

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"bookingms/internal/service"

	openapiTypes "github.com/oapi-codegen/runtime/types"
)

//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.8.2 -generate types,client -include-tags Notificaciones -package notificaciones -o client.gen.go ../../../../../contracts/externos/notificaciones.yaml

// DefaultTimeout is the explicit HTTP timeout enforced on calls to Notificaciones (G10).
const DefaultTimeout = 5 * time.Second

type Sender struct {
	client       *Client
	destinatario openapiTypes.Email
	timeout      time.Duration
}

// NewSender creates a Notificaciones client with the default 5 s timeout.
// fallbackRecipient may be empty if the caller JWT provides an email claim.
func NewSender(baseURL, fallbackRecipient string) (*Sender, error) {
	return NewSenderWithTimeout(baseURL, fallbackRecipient, DefaultTimeout)
}

func NewSenderWithTimeout(baseURL, fallbackRecipient string, timeout time.Duration) (*Sender, error) {
	endpoint, err := url.Parse(baseURL)
	if err != nil || endpoint.Host == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, errors.New("NOTIFICACIONES_URL debe ser una URL HTTP interna válida")
	}
	var recipient openapiTypes.Email
	if strings.TrimSpace(fallbackRecipient) != "" {
		address, err := mail.ParseAddress(fallbackRecipient)
		if err != nil || address.Address != fallbackRecipient {
			return nil, errors.New("NOTIFICACIONES_DEMO_DESTINATARIO debe ser un correo válido")
		}
		recipient = openapiTypes.Email(fallbackRecipient)
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	client, err := NewClient(baseURL, WithHTTPClient(&http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}))
	if err != nil {
		return nil, err
	}
	return &Sender{client: client, destinatario: recipient, timeout: timeout}, nil
}

func (s *Sender) Confirm(ctx context.Context, confirmation service.Confirmation) error {
	destinatario := s.destinatario
	if trimmed := strings.TrimSpace(confirmation.Recipient); trimmed != "" {
		if address, err := mail.ParseAddress(trimmed); err == nil && address.Address == trimmed {
			destinatario = openapiTypes.Email(trimmed)
		}
	}
	if destinatario == "" {
		return errors.New("no hay destinatario de correo disponible para Notificaciones")
	}

	reqCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	key := openapiTypes.UUID(confirmation.IdempotencyKey)
	response, err := s.client.EnviarNotificacion(reqCtx, &EnviarNotificacionParams{
		IdempotencyKey: &key,
		XRequestId:     &confirmation.RequestID,
	}, NotificacionRequest{
		Destinatario: destinatario,
		Asunto:       "Confirmación de reserva",
		Cuerpo:       fmt.Sprintf("Su reserva para el bloque %s a %s ha sido confirmada.", confirmation.StartAt, confirmation.EndAt),
	}, func(_ context.Context, req *http.Request) error {
		if confirmation.Authorization != "" {
			req.Header.Set("Authorization", confirmation.Authorization)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("error al contactar Notificaciones: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated && response.StatusCode != http.StatusOK {
		return fmt.Errorf("Notificaciones respondió HTTP %d", response.StatusCode)
	}
	var result NotificacionResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&result); err != nil {
		return fmt.Errorf("respuesta inválida de Notificaciones: %w", err)
	}
	if result.Estado != Pendiente && result.Estado != EnviadoMock && result.Estado != Enviado {
		return errors.New("Notificaciones no confirmó la solicitud de envío")
	}
	return nil
}
