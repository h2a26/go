# Tasks for the go backend repository. Run from the repository root.
COMPOSE := docker compose -f deploy/local/compose.yaml
BIN     := $(CURDIR)/bin
BUF     := $(BIN)/buf

# Integration tests use the local stack: the superuser on the trip database (each test
# makes and drops its own schema) and the local broker (each test makes its own topics).
TEST_ENV := TEST_DATABASE_URL=postgres://postgres:postgres@localhost:5432/trip?sslmode=disable \
            TEST_KAFKA_BROKERS=localhost:9092 \
            TEST_VALKEY_ADDR=localhost:6379

.PHONY: dev-up dev-down dev-status dev-restart dev-logs driver-phone kafka-tail postman postman-run dashboards sysmap
.PHONY: ci ci-tools check fmt-check generated meshpolicy vuln secrets certs maps-tiles maps-basemap migrate-maps run-maps up down reset ps logs tools proto test test-integration e2e vet lint build run-trip migrate-trip run-identity migrate-identity run-driver-supply migrate-driver-supply run-location run-pricing migrate-pricing run-dispatch migrate-dispatch run-device-gateway run-push-router openapi run-rider-bff run-driver-bff run-ops-bff run-devidp migrate-ledger run-ledger migrate-payments run-payments migrate-trust-safety run-trust-safety

VALHALLA_IMAGE := ghcr.io/valhalla/valhalla:3.9.3
OSM_EXTRACT    := https://download.openstreetmap.fr/extracts/asia/malaysia-latest.osm.pbf

up:       ## start the local stack and wait for it to be healthy (Valhalla once `make maps-tiles` has run, the map once `make maps-basemap` has, place search once `make maps-search` has)
	$(COMPOSE) up -d --wait postgres kafka valkey temporal lgtm kafka-ui redisinsight $(if $(wildcard data/maps/tiles.tar),valhalla) $(if $(wildcard data/maps/basemap/www/malaysia.json),basemap) $(if $(wildcard data/maps/photon/photon_data),photon)
	$(COMPOSE) up kafka-init
	go run ./tools/devca

certs:    ## create the local CA and service certificates in data/certs (ADR-0017); kept if present
	go run ./tools/devca

maps-tiles: ## download the Malaysia OSM extract (~260 MB) and build Valhalla tiles into data/maps (~2 min, ~620 MB)
	mkdir -p data/maps
	if [ ! -f data/maps/malaysia.osm.pbf ]; then \
		curl -fL -o data/maps/malaysia.osm.pbf.part $(OSM_EXTRACT) && mv data/maps/malaysia.osm.pbf.part data/maps/malaysia.osm.pbf; fi
	docker run --rm -v $(CURDIR)/data/maps:/data -v $(CURDIR)/deploy/local/valhalla:/scripts:ro \
		--entrypoint /scripts/build-tiles.sh $(VALHALLA_IMAGE)
	$(COMPOSE) up -d --wait --force-recreate valhalla

maps-basemap: ## build the map the apps draw from the same extract and serve it on :8090 (needs `make maps-tiles`; downloads ~2.5 GB once)
	./deploy/local/basemap/build.sh
	$(COMPOSE) up -d --wait --force-recreate basemap

maps-search: ## build the place search index from the same extract and serve it on :2322 (needs `make maps-tiles`; downloads ~540 MB once)
	./deploy/local/photon/build.sh
	$(COMPOSE) up -d --wait --force-recreate photon

down:     ## stop the stack, keep data
	$(COMPOSE) down

reset:    ## stop the stack and delete its volumes
	$(COMPOSE) down -v

ps:
	$(COMPOSE) ps

dev-up:   ## build, migrate and start every service on the host against the stack, logs in build/dev/logs (docs/06-delivery/local-stack.md)
	tools/scripts/dev.sh up

dev-down: ## stop the services dev-up started
	tools/scripts/dev.sh down

dev-status: ## each service's readiness and ports
	tools/scripts/dev.sh status

dev-restart: ## rebuild and restart one service: make dev-restart S=payments
	tools/scripts/dev.sh restart $(S)

dev-logs: ## follow one service's log: make dev-logs S=payments
	tools/scripts/dev.sh logs $(S)

kafka-tail: ## print a topic's records as JSON, decoded by ce_type, locations hidden: make kafka-tail TOPIC=payment.charge.lifecycle.v1 [ARGS="-from-start -n 20"]
	@test -n "$(TOPIC)" || { echo 'usage: make kafka-tail TOPIC=<topic> [ARGS="-from-start -n 20 -locations"]'; exit 2; }
	go run ./tools/kafkatail -topic $(TOPIC) $(ARGS)

driver-phone: ## a driver's phone for the Postman collection on 127.0.0.1:9799: holds the gateway stream, reports locations, drives trips
	go run ./tools/driverphone

postman:  ## regenerate the Postman collection and environment in api/postman from tools/postmangen
	go run ./tools/postmangen -out api/postman

postman-run: ## run the whole Postman collection with Newman against `make dev-up` and `make driver-phone` (needs Node; downloads newman 6.2.3 once)
	npx --yes newman@6.2.3 run api/postman/go-local.postman_collection.json -e api/postman/go-local.postman_environment.json --bail

logs:
	$(COMPOSE) logs -f --tail=100

tools:    ## install the pinned code generators into bin/
	GOBIN=$(BIN) go install github.com/bufbuild/buf/cmd/buf@v1.74.0
	GOBIN=$(BIN) go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
	GOBIN=$(BIN) go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
	GOBIN=$(BIN) go install connectrpc.com/connect/cmd/protoc-gen-connect-go@v1.21.1
	GOBIN=$(BIN) go install github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.8.2

ci-tools: ## install the pinned CI checkers into bin/ (ADR-0019)
	GOBIN=$(BIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
	GOBIN=$(BIN) go install golang.org/x/vuln/cmd/govulncheck@v1.10.0
	GOBIN=$(BIN) go install github.com/zricethezav/gitleaks/v8@v8.30.1

proto:    ## lint the contracts and regenerate gen/ (needs `make tools`)
	$(BUF) lint api/proto
	$(BUF) generate api/proto

openapi:  ## regenerate the BFF servers in gen/openapi from api/openapi (needs `make tools`)
	$(BIN)/oapi-codegen -config api/openapi/rider.cfg.yaml api/openapi/rider.yaml
	$(BIN)/oapi-codegen -config api/openapi/driver.cfg.yaml api/openapi/driver.yaml
	$(BIN)/oapi-codegen -config api/openapi/ops.cfg.yaml api/openapi/ops.yaml

test:     ## unit and property tests; integration tests skip
	go test -race ./...

test-integration: ## everything, against the stack from `make up`
	$(TEST_ENV) go test -race -count=1 ./...

e2e:      ## end-to-end test (ADR-0014 D8): builds and starts every service against the stack from `make up`, books a ride through the BFFs
	go test -tags e2e -count=1 -timeout 10m -v ./e2e/...

vet:
	go vet ./...
	go vet -tags e2e ./e2e/...

lint:     ## golangci-lint (.golangci.yml); needs `make ci-tools`
	$(BIN)/golangci-lint run ./...

# CI (ADR-0019): `make ci` is what .github/workflows/ci.yaml runs, so a change that passes
# here passes there. Needs `make tools ci-tools`.
ci: check test vuln secrets ## everything ci.yaml checks

check: fmt-check vet lint generated ## formatting, vet, lint, contracts and generated code
	$(BUF) lint api/proto
	if git rev-parse --verify -q origin/main >/dev/null; then \
		$(BUF) breaking api/proto --against '.git#ref=origin/main,subdir=api/proto'; fi

fmt-check:
	@out=$$(gofmt -l internal services tools e2e); if [ -n "$$out" ]; then echo "not gofmt-ed:"; echo "$$out"; exit 1; fi

meshpolicy: ## regenerate the Istio AuthorizationPolicy from internal/rpcpolicy (ADR-0017)
	go run ./tools/meshpolicy > deploy/k8s/mesh/authorization-policies.yaml

generated: ## the generated code, mesh policy, Postman collection, system map and dashboards match their sources
	@sum() { find gen deploy/k8s/mesh api/postman deploy/local/observability/grafana docs/02-hla/system-map.md docs/02-hla/flows.md docs/02-hla/endpoints.md -type f -exec shasum {} + | sort | shasum; }; before=$$(sum); \
	$(MAKE) -s proto openapi meshpolicy postman sysmap dashboards >/dev/null; \
	if [ "$$(sum)" != "$$before" ]; then echo "generated files were stale: run make proto openapi meshpolicy postman sysmap dashboards and commit the result"; exit 1; fi

sysmap: ## draw the system map, the flows and the endpoint tables in docs/02-hla from the source
	go run ./tools/sysmap

dashboards: sysmap ## regenerate the Grafana dashboards in deploy/local/observability/grafana/dashboards from generate.py
	python3 -I deploy/local/observability/grafana/generate.py deploy/local/observability/grafana/dashboards

vuln:     ## known vulnerabilities in the code paths we call (govulncheck)
	$(BIN)/govulncheck ./...

secrets:  ## committed secrets in the history (gitleaks, .gitleaks.toml)
	$(BIN)/gitleaks git --no-banner --redact .

build:
	go build -o bin/ ./services/... ./tools/...

migrate-trip: ## apply the trip schema to the local database
	set -a && . deploy/local/.env && set +a && go run ./services/trip/cmd/trip migrate

run-trip: ## run the trip service on the host against the stack (copy deploy/local/.env.example to .env first)
	set -a && . deploy/local/.env && set +a && go run ./services/trip/cmd/trip serve

migrate-identity: ## apply the identity schema to the local database
	set -a && . deploy/local/.env && set +a && go run ./services/identity/cmd/identity migrate

run-identity: ## run the identity service on the host (gRPC :9200, admin :9201, JWKS :9202)
	set -a && . deploy/local/.env && set +a && go run ./services/identity/cmd/identity serve

migrate-driver-supply: ## apply the driver-supply schema to the local database
	set -a && . deploy/local/.env && set +a && go run ./services/driver-supply/cmd/driver-supply migrate

run-driver-supply: ## run driver-supply on the host (gRPC :9300, admin :9301); needs run-identity for liveness
	set -a && . deploy/local/.env && set +a && go run ./services/driver-supply/cmd/driver-supply serve

run-location: ## run location on the host, both roles (gRPC :9400, admin :9401); reconciles with run-trip and run-driver-supply
	set -a && . deploy/local/.env && set +a && go run ./services/location/cmd/location serve

migrate-pricing: ## apply the pricing schema to the local database
	set -a && . deploy/local/.env && set +a && go run ./services/pricing/cmd/pricing migrate

run-pricing: ## run pricing on the host (gRPC :9500, admin :9501); pickup ETAs from run-location
	set -a && . deploy/local/.env && set +a && go run ./services/pricing/cmd/pricing serve

migrate-maps: ## apply the maps schema to the local database
	set -a && . deploy/local/.env && set +a && go run ./services/maps/cmd/maps migrate

run-maps: ## run maps on the host (gRPC :9920, admin :9921); routes over Valhalla from make maps-tiles
	set -a && . deploy/local/.env && set +a && go run ./services/maps/cmd/maps serve

migrate-dispatch: ## apply the dispatch schema to the local database
	set -a && . deploy/local/.env && set +a && go run ./services/dispatch/cmd/dispatch migrate

run-dispatch: ## run dispatch on the host (gRPC :9600, admin :9601); needs run-location, run-trip and run-driver-supply
	set -a && . deploy/local/.env && set +a && go run ./services/dispatch/cmd/dispatch serve

run-device-gateway: ## run the device gateway on the host (apps :9700 UDP+TCP, admin :9701, internal gRPC :9702)
	set -a && . deploy/local/.env && set +a && go run ./services/device-gateway/cmd/device-gateway serve

run-push-router: ## run push-router on the host (admin :9801); delivers device.outbound.v1 through run-device-gateway
	set -a && . deploy/local/.env && set +a && go run ./services/push-router/cmd/push-router serve

run-rider-bff: ## run rider-bff on the host (HTTP :8100, admin :8101); calls identity, trip, pricing, location, driver-supply
	set -a && . deploy/local/.env && set +a && go run ./services/rider-bff/cmd/rider-bff serve

run-driver-bff: ## run driver-bff on the host (HTTP :8200, admin :8201); calls identity, driver-supply, dispatch, trip, pricing
	set -a && . deploy/local/.env && set +a && go run ./services/driver-bff/cmd/driver-bff serve

run-ops-bff: ## run ops-bff on the host (HTTP :8300, admin :8301); staff sign in through run-devidp, audit to ops.audit.v1
	set -a && . deploy/local/.env && set +a && go run ./services/ops-bff/cmd/ops-bff serve

run-devidp: ## run the stand-in staff IdP for ops-bff (:8400); sign in at http://localhost:8300/v1/auth/login
	go run ./tools/devidp

migrate-ledger: ## apply the ledger schema to the local database
	set -a && . deploy/local/.env && set +a && go run ./services/ledger/cmd/ledger migrate

run-ledger: ## run ledger on the host (gRPC :9900, admin :9901); posts journals from trip and payment events
	set -a && . deploy/local/.env && set +a && go run ./services/ledger/cmd/ledger serve

migrate-payments: ## apply the payments schema to the local database
	set -a && . deploy/local/.env && set +a && go run ./services/payments/cmd/payments migrate

run-payments: ## run payments on the host (gRPC :9910, admin :9911, test card page :9912); needs Temporal and run-ledger
	set -a && . deploy/local/.env && set +a && go run ./services/payments/cmd/payments serve

migrate-trust-safety: ## apply the trust-safety schema to the local database
	set -a && . deploy/local/.env && set +a && go run ./services/trust-safety/cmd/trust-safety migrate

run-trust-safety: ## run trust-safety on the host (gRPC :9930, admin :9931); SOS, safety cases, share links
	set -a && . deploy/local/.env && set +a && go run ./services/trust-safety/cmd/trust-safety serve
