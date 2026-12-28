# Shortcuts for work that takes several commands. Everything else is one Bazel
# command, such as "bazel build //..." or "bazel test //object:object_test".

GO := bazel run --noshow_progress --ui_event_filters=-info --show_result=0 @rules_go//go --

.PHONY: help
help: ## List these commands
	@awk -F ':.*## ' '/^[a-z-]+:.*## / { printf "make %-8s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

.PHONY: test
test: ## Build and test everything
	bazel test //...

# Where "make install" puts scm.
BIN ?= $(HOME)/.local/bin

.PHONY: install
install: ## Build scm, and copy it to ~/.local/bin or the folder in BIN
	bazel build --stamp //cmd/scm
	mkdir -p $(BIN)
	install -m 755 "$$(bazel cquery --ui_event_filters=-info --noshow_progress --stamp --output=files //cmd/scm)" $(BIN)/scm

.PHONY: tidy
tidy: ## Format the code, and update every file that is made from others
	$(GO) mod tidy
	$(GO) fmt ./...
	bazel mod tidy
	bazel run //:gazelle
	bazel run //api:generate
