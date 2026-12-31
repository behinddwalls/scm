# Shortcuts for work that takes several commands. Everything else is one Bazel
# command, such as "./tools/bazel build //..." or
# "./tools/bazel test //platform/base/object:object_test".

RUN := ./tools/bazel run --noshow_progress --ui_event_filters=-info --show_result=0
GO := $(RUN) @rules_go//go --
COMPOSE := $(RUN) //tools:compose -- --file "$(CURDIR)/example/scm-server/compose.yaml" --project-directory "$(CURDIR)" --profile server

.PHONY: help
help: ## List these commands
	@awk -F ':.*## ' '/^[a-z-]+:.*## / { printf "make %-8s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

.PHONY: try
try: start ## Start the server, make a first change on it, and open a shell to go on
	@$(RUN) --stamp //tools/try -- "$$($(MAKE) --no-print-directory url)"

# This stops the old server first, because an update of the database needs that.
.PHONY: start
start: ## Build the server, and start it with Postgres and an S3 server
	$(RUN) //tools/env
	./tools/bazel run --stamp //example/scm-server:load
	$(COMPOSE) down
	$(COMPOSE) up -d --wait
	@echo "The server is at $$($(MAKE) --no-print-directory url). The token to log in with is in .env, unless your shell sets SCM_ADMIN_TOKEN."

.PHONY: url
url: ## Print the address of the server
	@address=$$($(COMPOSE) port scm-server 8080) && echo "http://$$address"

.PHONY: stop
stop: ## Stop the server, and keep its data
	$(COMPOSE) down

.PHONY: reset
reset: ## Stop the server, and delete its data
	$(COMPOSE) down --volumes

.PHONY: logs
logs: ## Follow what the server logs
	$(COMPOSE) logs --follow scm-server

.PHONY: test
test: ## Build and test everything
	./tools/bazel test //...

# Where "make install" puts scm.
BIN ?= $(HOME)/.local/bin

.PHONY: install
install: ## Build scm, and copy it to ~/.local/bin or the folder in BIN
	./tools/bazel build --stamp //cli/scm
	mkdir -p $(BIN)
	install -m 755 "$$(./tools/bazel cquery --ui_event_filters=-info --noshow_progress --stamp --output=files //cli/scm)" $(BIN)/scm

.PHONY: tidy
tidy: ## Format the code, and update every file that is made from others
	$(GO) mod tidy
	$(GO) fmt ./...
	./tools/bazel mod tidy
	./tools/bazel run //:gazelle
	$(RUN) //tools/licences -- ./cli/scm cli/scm/release/THIRD_PARTY_LICENSES
	./tools/bazel run //api:generate
