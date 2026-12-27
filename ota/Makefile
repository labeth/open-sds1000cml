# open-sds OTA — build the device agent (ARMv7 static) and host otactl,
# and lay out a USB stick tree under dist/.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short=12 HEAD 2>/dev/null || echo unknown)
# Honor SOURCE_DATE_EPOCH (reproducible-builds.org): with it set, two builds of
# the same tree stamp the same Built and hash bit-identically.
# `date -d @sec` is GNU, `date -r sec` is BSD/macOS — try both.
ifdef SOURCE_DATE_EPOCH
BUILT ?= $(shell date -u -d "@$(SOURCE_DATE_EPOCH)" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -r "$(SOURCE_DATE_EPOCH)" +%Y-%m-%dT%H:%M:%SZ)
else
BUILT ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
endif
# -buildvcs=false on every build: the version and commit are stamped here, so a binary
# carries no VCS state and builds the same in a CI checkout, a worktree or a plain tree.
LDFLAGS := -s -w \
  -X github.com/labeth/open-sds1000cml/ota/internal/buildinfo.Version=$(VERSION) \
  -X github.com/labeth/open-sds1000cml/ota/internal/buildinfo.Commit=$(COMMIT) \
  -X github.com/labeth/open-sds1000cml/ota/internal/buildinfo.Built=$(BUILT)

DIST := dist

.PHONY: all agent otactl sdsdiag diag-zip test vet dist clean

all: agent otactl

agent:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 \
	  go build -trimpath -buildvcs=false -ldflags "$(LDFLAGS)" -o $(DIST)/agent-arm ./cmd/agent

otactl:
	CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "$(LDFLAGS)" -o $(DIST)/otactl ./cmd/otactl

# The diagnostics stick's collector (diagstick/README.txt), for the scope.
sdsdiag:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 \
	  go build -trimpath -buildvcs=false -ldflags "$(LDFLAGS)" -o $(DIST)/sdsdiag-arm ./cmd/sdsdiag

# The diagnostics stick as a zip whose contents go on a stick's root
# (DIAG_ZIP names it); reproducible as mkstick's. It carries the probe
# images and the app for its takeover stage.
DIAG_ZIP ?= $(DIST)/open-sds1000cml-$(VERSION)-diagnostics.zip
diag-zip: sdsdiag
	$(MAKE) -C ../app app
	./mkdiagstick.sh $(DIST)/sdsdiag-arm ../app/dist/app-arm ../fpga/bitstreams/probe.rbf ../fpga/bitstreams/probepull.rbf $(DIAG_ZIP)

test:
	go test ./...

vet:
	go vet ./...

# Lay out the USB stick tree under dist/stick (copy to the real stick after).
dist: agent otactl
	rm -rf $(DIST)/stick
	mkdir -p $(DIST)/stick/ota/logs $(DIST)/stick/agent-slots/A $(DIST)/stick/agent-slots/B \
	         $(DIST)/stick/agent-slots/staging
	cp boot/startup.sh $(DIST)/stick/startup.sh
	cp boot/commands   $(DIST)/stick/commands
	cp boot/agent.env.example $(DIST)/stick/ota/agent.env
	cp $(DIST)/agent-arm $(DIST)/stick/ota/agent.A
	cp $(DIST)/agent-arm $(DIST)/stick/ota/agent.B
	printf 'A\n' > $(DIST)/stick/ota/agent.active
	printf 'A\n' > $(DIST)/stick/ota/agent.confirmed
	printf 'A\n' > $(DIST)/stick/agent-slots/active
	printf 'A\n' > $(DIST)/stick/agent-slots/confirmed
	@echo "stick tree ready under $(DIST)/stick — review ota/agent.env, then copy to the USB device"

clean:
	rm -rf $(DIST)
