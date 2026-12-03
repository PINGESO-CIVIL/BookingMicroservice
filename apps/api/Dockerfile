FROM golang:1.27.4-alpine3.23@sha256:f70850ef6ce341e8b6427f677049145d63c0b7ce002d4d7e3d464828b1b96dcd AS go-deps
WORKDIR /src
COPY apps/api/go.mod apps/api/go.sum ./
RUN go mod download

FROM go-deps AS backend-build
ARG VERSION=dev
COPY apps/api/cmd/api ./cmd/api
COPY apps/api/internal/ ./internal/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/bookingms-api ./cmd/api

FROM swaggerapi/swagger-ui:v5.32.14@sha256:3d93169968848d371a6a56ca1ab18b47a8906ba461b8eba0688866354f5431d5 AS swagger

FROM gcr.io/distroless/static-debian13:nonroot@sha256:f7f8f729987ad0fdf6b05eeeae94b26e6a0f613bdf46feea7fc40f7bd72953e6 AS backend
COPY --from=backend-build /out/bookingms-api /bookingms-api
COPY --from=swagger /usr/share/nginx/html/swagger-ui.css /usr/share/nginx/html/swagger-ui-bundle.js /usr/share/nginx/html/swagger-ui-bundle.js.LICENSE.txt /docs/
COPY contracts/openapi.yaml /docs/openapi.yaml
USER 65532:65532
EXPOSE 8080
HEALTHCHECK --interval=5s --timeout=4s --start-period=5s --retries=12 CMD ["/bookingms-api", "healthcheck"]
ENTRYPOINT ["/bookingms-api"]
