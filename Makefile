.PHONY: up down build test test-integration lint vet security check k8s-platform k8s-secrets

up:
	@./scripts/start.sh

down:
	@./scripts/stop.sh

build:
	go build ./...

test:
	go test -race -count=1 ./...

test-integration:
	go test -race -count=1 -tags=integration -v ./pkg/...

vet:
	go vet ./...

lint:
	golangci-lint run ./...

security:
	govulncheck ./...
	gosec ./...

check: vet test lint build

k8s-platform:
	@echo "Installing ESO..."
	helm repo add external-secrets https://charts.external-secrets.io
	helm repo update
	helm install external-secrets external-secrets/external-secrets -n external-secrets --create-namespace
	@echo "Deploying Vault..."
	kubectl apply -f k8s/platform/vault.yaml

k8s-secrets:
	@echo "Configuring Secrets..."
	kubectl apply -f k8s/secrets/secret-store.yaml
	kubectl apply -f k8s/secrets/external-secret.yaml
	@echo "Waiting for Vault..."
	kubectl wait --for=condition=ready pod -l app=vault --timeout=60s
	@echo "Writing secret to Vault (Dev Mode)..."
	kubectl exec deploy/vault -- vault kv put secret/project/config POSTGRES_PASSWORD=secret_password_from_vault
