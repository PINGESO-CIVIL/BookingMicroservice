package api

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"bookingms/internal/service"

	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
)

type Authorizer func(authorization, permission string) (service.Principal, *service.Fault)

type agendaClaims struct {
	jwt.RegisteredClaims
	Permisos    []string `json:"permisos"`
	Permissions []string `json:"permissions"`
	Email       string   `json:"email,omitempty"`
}

// NewJWTAuthorizer validates tokens issued by the configured identity service.
func NewJWTAuthorizer(ctx context.Context, issuer, audience, jwksURL string) (Authorizer, error) {
	endpoint, err := url.Parse(jwksURL)
	if err != nil || endpoint.Host == "" || endpoint.Scheme != "https" || endpoint.User != nil || strings.TrimSpace(issuer) == "" || strings.TrimSpace(audience) == "" {
		return nil, errors.New("configura el emisor, la audiencia y una URL HTTPS de JWKS")
	}
	failMissingKeys := false
	keys, err := keyfunc.NewDefaultOverrideCtx(ctx, []string{jwksURL}, keyfunc.Override{
		HTTPTimeout: 5 * time.Second, RateLimitWaitMax: 5 * time.Second,
		NoErrorReturnFirstHTTPReq: &failMissingKeys,
	})
	if err != nil {
		return nil, err
	}
	return jwtAuthorizer(issuer, audience, keys.Keyfunc), nil
}

func jwtAuthorizer(issuer, audience string, keyFunc jwt.Keyfunc) Authorizer {
	parser := jwt.NewParser(jwt.WithIssuer(issuer), jwt.WithAudience(audience), jwt.WithExpirationRequired(),
		jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg(), jwt.SigningMethodRS256.Alg()}))
	return func(header, permission string) (service.Principal, *service.Fault) {
		raw, ok := strings.CutPrefix(header, "Bearer ")
		if !ok || raw == "" {
			return service.Principal{}, &service.Fault{Code: "UNAUTHENTICATED", Message: "Se requiere autenticación."}
		}
		var claims agendaClaims
		token, err := parser.ParseWithClaims(raw, &claims, keyFunc)
		if err != nil || !token.Valid || claims.Subject == "" {
			return service.Principal{}, &service.Fault{Code: "UNAUTHENTICATED", Message: "Se requiere autenticación."}
		}
		permissions := claims.Permisos
		if permissions == nil {
			permissions = claims.Permissions
		}
		if !slices.Contains(permissions, permission) {
			return service.Principal{}, &service.Fault{Code: "FORBIDDEN", Message: "Operación no autorizada."}
		}
		iss := claims.Issuer
		if iss == "" {
			iss = issuer
		}
		return service.Principal{
			Issuer:  iss,
			Subject: claims.Subject,
			Email:   claims.Email,
		}, nil
	}
}

func operationPermission(op operation) string {
	if op.name == "listAdminReservations" {
		return "reservas:administrar"
	}
	if op.admin {
		return "recursos:administrar"
	}
	switch op.name {
	case "listResources", "getResourceAvailability":
		return "recursos:leer"
	case "createReservation", "updateReservation", "cancelReservation":
		return "reservas:operar"
	default:
		return "reservas:leer"
	}
}
