include .env
export

.PHONY: migrate-up migrate-down migrate-status migrate-create

migrate-up:
	goose up

migrate-down:
	goose down

migrate-status:
	goose status

migrate-create:
	@read -p "Migration name: " name; \
	goose create $$name sql

sqlc:
	sqlc generate
