GO_IMAGE ?= golang:1.22
DOCKER = docker run --rm
MOUNTS = -v "$(CURDIR):/src" -v tep-go-mod:/go/pkg/mod -v tep-go-build:/root/.cache/go-build -w /src $(GO_IMAGE)
RUN = sh -c "tr -d '\015' < scripts/in-container.sh | sh -s --"

.PHONY: all test full ci build live
all:
	$(DOCKER) $(MOUNTS) $(RUN) all
full:
	$(DOCKER) $(MOUNTS) $(RUN) full
ci:
	$(DOCKER) $(MOUNTS) $(RUN) ci
test:
	$(DOCKER) $(MOUNTS) $(RUN) test
build:
	$(DOCKER) $(MOUNTS) $(RUN) build
# Opt-in live smoke test; keys are passed by name from your environment (never printed).
live:
	$(DOCKER) $(if $(OPENAI_API_KEY),-e OPENAI_API_KEY) $(if $(ANTHROPIC_API_KEY),-e ANTHROPIC_API_KEY) $(MOUNTS) $(RUN) live
