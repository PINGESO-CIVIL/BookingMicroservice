.PHONY: generate sqlc externos migrate

generate: sqlc externos
	pnpm codegen

sqlc:
	go -C apps/api run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.29.0 generate

externos:
	pnpm codegen:externos

migrate:
	go -C apps/api run github.com/pressly/goose/v3/cmd/goose@v3.24.1 -dir db/migrations -table public.goose_db_version up
